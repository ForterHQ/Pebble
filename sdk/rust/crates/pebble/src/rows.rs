//! 设备库、账号本地库和同步库共享的模型操作。
use crate::{
    query::{Cardinality, Filter, Order, Query, Step},
    sync::ReplicaError,
    CancellationToken, Database, Error, Field, Model, Observation, PebbleClient, Predicate, RowSet,
    Value, WriteResult,
};
use pebble_model::{changes, Fields};
use serde_json::Value as Json;
use std::marker::PhantomData;

type Result<T> = std::result::Result<T, ReplicaError>;

/// 选择查询的排序方向。
pub enum Direction {
    Asc,
    Desc,
}

/// 模型操作绑定创建时的账号或本地数据库。
#[derive(Clone, Copy)]
pub struct ModelDatabase<'a>(Store<'a>);

#[derive(Clone, Copy)]
enum Store<'a> {
    Synced(&'a PebbleClient, u64),
    Local(&'a Database),
}

impl PebbleClient {
    /// 获取当前账号的同步对象数据库。
    pub fn database(&self) -> ModelDatabase<'_> {
        ModelDatabase(Store::Synced(
            self,
            *self.service().account_changes().borrow(),
        ))
    }
}

fn invalid(error: impl ToString) -> ReplicaError {
    Error::InvalidArgument(error.to_string()).into()
}

fn fields<M: Model>(model: &M) -> Result<Fields> {
    let Json::Object(mut fields) = serde_json::to_value(model).map_err(invalid)? else {
        return Err(invalid("模型必须编码为对象"));
    };
    fields.remove("id");
    for key in M::READ_ONLY {
        fields.remove(*key);
    }
    Ok(fields)
}

fn decode<M: Model>(set: &RowSet) -> Result<Vec<M>> {
    set.rows
        .iter()
        .map(|row| {
            let mut record = Fields::new();
            for (name, value) in set.columns.iter().zip(row) {
                let json = match value {
                    Value::Null => Json::Null,
                    Value::Text(text) if M::JSON_FIELDS.contains(&name.as_str()) => {
                        serde_json::from_str(text)
                            .map_err(|e| invalid(format!("{}.{name}: {e}", M::TABLE)))?
                    }
                    Value::Integer(n) if M::BOOL_FIELDS.contains(&name.as_str()) => {
                        Json::Bool(*n != 0)
                    }
                    Value::Integer(n) => Json::from(*n),
                    Value::Real(n) => Json::from(*n),
                    Value::Text(s) => Json::from(s.clone()),
                    Value::Blob(bytes) => Json::from(bytes.clone()),
                };
                record.insert(name.clone(), json);
            }
            serde_json::from_value(Json::Object(record))
                .map_err(|e| invalid(format!("{}: {e}", M::TABLE)))
        })
        .collect()
}

fn plan<M: Model>(action: &str) -> Query {
    Query {
        table: M::TABLE.into(),
        action: action.into(),
        model: true,
        columns: Some("*".into()),
        ..Query::default()
    }
}

fn by_id<M: Model>(id: &str, action: &str) -> Query {
    let mut query = plan::<M>(action);
    query.filters.push(Filter::compare("id", "eq", id));
    query.cardinality = Some(Cardinality { min: 1, max: 1 });
    query
}

/// 事务结果。同步库写入成功后可按事务号查询回执。
pub struct ModelReceipt {
    pub transaction_id: Option<i64>,
    pub changed_count: u64,
}

/// 在一次本地事务中按顺序执行多表写入。
#[derive(Default)]
pub struct ModelTransaction {
    steps: Vec<Step>,
}

impl ModelTransaction {
    /// 为新对象分配 ID，返回的 ID 可供同一事务的关联字段使用。
    pub fn insert<M: Model>(&mut self, model: &M) -> Result<String> {
        let id = if model.id().is_empty() {
            crate::new_record_id()?
        } else {
            model.id().to_owned()
        };
        let mut values = fields(model)?;
        values.retain(|_, value| !value.is_null());
        values.insert("id".into(), Json::String(id.clone()));
        let mut query = plan::<M>("insert");
        query.values.push(values);
        self.steps.push(Step::Query(query));
        Ok(id)
    }

    /// 仅写入变化字段，同时检查旧值以识别并发修改。
    pub fn update<M: Model>(&mut self, original: &M, edited: &M) -> Result<()> {
        if original.id().is_empty() || original.id() != edited.id() {
            return Err(invalid("更新时不可修改主键"));
        }
        let (patch, mut expected) = changes(&fields(original)?, fields(edited)?);
        let mut query = by_id::<M>(
            original.id(),
            if patch.is_empty() { "select" } else { "update" },
        );
        for field in M::JSON_FIELDS {
            if let Some(value) = expected.get_mut(*field) {
                if !value.is_null() {
                    *value = Json::String(value.to_string());
                }
            }
        }
        query.expected = expected;
        if !patch.is_empty() {
            query.values.push(patch);
        }
        self.steps.push(Step::Query(query));
        Ok(())
    }

    /// 删除已存在的对象。
    pub fn delete<M: Model>(&mut self, model: &M) {
        self.steps
            .push(Step::Query(by_id::<M>(model.id(), "delete")));
    }
}

impl<'a> ModelDatabase<'a> {
    /// 使用设备库或账号本地库建立模型访问入口。
    pub fn local(database: &'a Database) -> Self {
        Self(Store::Local(database))
    }

    /// 创建类型安全的模型查询。
    pub fn from<M: Model>(&self) -> ModelQuery<'a, M> {
        ModelQuery {
            database: *self,
            query: plan::<M>("select"),
            marker: PhantomData,
        }
    }
    /// 按主键查找单个模型。
    pub async fn get<M: Model>(&self, id: &str) -> Result<Option<M>> {
        let mut query = self.from::<M>();
        query.query.filters.push(Filter::compare("id", "eq", id));
        query.first().await
    }
    async fn execute(&self, mut steps: Vec<Step>) -> Result<(Option<i64>, WriteResult)> {
        let cancel = CancellationToken::new();
        match self.0 {
            Store::Synced(client, generation) => {
                let db = client.replica_for(generation).await?;
                db.transport.bind_steps(&mut steps);
                let (id, write) = db.replica.write_rows(steps, cancel).await?;
                Ok(((id.0 > 0).then_some(id.0), write))
            }
            Store::Local(db) => Ok((None, db.write_local_rows(steps, cancel).await?)),
        }
    }
    /// 原子写入一组对象，闭包失败时不提交。
    pub async fn transaction(
        &self,
        build: impl FnOnce(&mut ModelTransaction) -> Result<()>,
    ) -> Result<ModelReceipt> {
        let mut tx = ModelTransaction::default();
        build(&mut tx)?;
        let (transaction_id, write) = self.execute(tx.steps).await?;
        Ok(ModelReceipt {
            transaction_id,
            changed_count: write.changed_rows,
        })
    }
    /// 批量新增并按输入顺序返回持久化的对象。
    pub async fn insert_many<M: Model>(&self, models: &[M]) -> Result<Vec<M>> {
        if models.is_empty() {
            return Ok(Vec::new());
        }
        let mut query = plan::<M>("insert");
        for model in models {
            let mut values = fields(model)?;
            values.retain(|_, v| !v.is_null());
            if !model.id().is_empty() {
                values.insert("id".into(), model.id().into());
            }
            query.values.push(values);
        }
        let (_, write) = self.execute(vec![Step::Query(query)]).await?;
        decode(&write.results[0])
    }
    /// 新建对象并返回分配主键后的模型。
    pub async fn insert<M: Model>(&self, model: &M) -> Result<M> {
        self.insert_many(std::slice::from_ref(model))
            .await?
            .pop()
            .ok_or_else(|| invalid("新增对象失败"))
    }
    /// 基于原始快照编辑对象，保留其他客户端修改的无关字段。
    pub async fn update<M: Model + Clone>(
        &self,
        model: &M,
        edit: impl FnOnce(&mut M),
    ) -> Result<M> {
        let mut edited = model.clone();
        edit(&mut edited);
        let mut tx = ModelTransaction::default();
        tx.update(model, &edited)?;
        let (_, write) = self.execute(tx.steps).await?;
        decode(&write.results[0])?
            .pop()
            .ok_or_else(|| invalid("记录已删除"))
    }
    /// 删除模型并返回事务回执。
    pub async fn delete<M: Model>(&self, model: &M) -> Result<ModelReceipt> {
        self.transaction(|tx| {
            tx.delete(model);
            Ok(())
        })
        .await
    }
}

pub struct ModelQuery<'a, M> {
    database: ModelDatabase<'a>,
    query: Query,
    marker: PhantomData<M>,
}
impl<M: Model> ModelQuery<'_, M> {
    /// 按同一模型的字段组合过滤条件。
    pub fn filter(mut self, predicate: Predicate<M>) -> Self {
        fn compile(expression: pebble_model::Expression) -> Filter {
            use pebble_model::Expression;
            match expression {
                Expression::Compare(field, op, value) => Filter::compare(field, op, value),
                Expression::And(children) => {
                    Filter::and(children.into_iter().map(compile).collect())
                }
                Expression::Or(children) => Filter::or(children.into_iter().map(compile).collect()),
            }
        }
        self.query.filters.push(compile(predicate.expression));
        self
    }
    /// 添加排序条件，按调用顺序确定优先级。
    pub fn order<T>(mut self, field: Field<M, T>, direction: Direction) -> Self {
        self.query
            .order
            .push(Order::new(field.name, matches!(direction, Direction::Asc)));
        self
    }
    /// 限制最大返回条数。
    pub fn limit(mut self, count: u32) -> Self {
        self.query.limit = Some(count);
        self
    }
    /// 读取所有匹配的模型。
    pub async fn fetch(mut self) -> Result<Vec<M>> {
        let rows = match self.database.0 {
            Store::Synced(client, generation) => {
                let db = client.replica_for(generation).await?;
                db.transport.bind_query(&mut self.query);
                db.replica.query(vec![self.query.read()?]).await?.remove(0)
            }
            Store::Local(db) => {
                db.query(self.query.read()?, CancellationToken::new())
                    .await?
            }
        };
        decode(&rows)
    }
    /// 获取第一条记录，查无结果时返回 None。
    pub async fn first(self) -> Result<Option<M>> {
        let limit = self.query.limit.unwrap_or(1).min(1);
        Ok(self.limit(limit).fetch().await?.pop())
    }
    /// 订阅初始结果与后续已提交的快照。
    pub async fn watch(mut self) -> Result<ModelObservation<M>> {
        let observer = match self.database.0 {
            Store::Synced(client, generation) => {
                let db = client.replica_for(generation).await?;
                db.transport.bind_query(&mut self.query);
                db.replica.watch(vec![self.query.read()?])?
            }
            Store::Local(db) => db.watch(vec![self.query.read()?])?,
        };
        Ok(ModelObservation {
            observer,
            marker: PhantomData,
        })
    }
}

pub struct ModelObservation<M> {
    observer: Observation,
    marker: PhantomData<M>,
}
impl<M: Model> ModelObservation<M> {
    /// 等待下一份模型列表，观察结束后返回 None。
    pub async fn next(&self) -> Result<Option<Vec<M>>> {
        self.observer
            .next()
            .await?
            .map(|snapshot| decode(&snapshot[0]))
            .transpose()
    }
    /// 结束订阅。
    pub fn cancel(&self) {
        self.observer.cancel()
    }
}
