//! 同步库的链式查询，绑定发起时的账号。
use crate::{
    query::{Cardinality, Filter, Order, Query, Step},
    sync::ReplicaError,
    CancellationToken, PebbleClient, RowSet, SqlStatement,
};
use serde_json::{Map, Value};

/// 选择查询的排序方向。
pub enum Direction {
    Asc,
    Desc,
}

pub struct Rows<'a> {
    client: &'a PebbleClient,
    generation: u64,
}

impl PebbleClient {
    /// 操作当前账号的同步数据，切换账号后旧查询自动失效。
    pub fn database(&self) -> Rows<'_> {
        Rows {
            client: self,
            generation: *self.service().account_changes().borrow(),
        }
    }
}

impl<'a> Rows<'a> {
    /// 创建可继续组合的查询。
    pub fn from(&self, table: impl Into<String>) -> RowQuery<'a> {
        RowQuery {
            client: self.client,
            generation: self.generation,
            query: Query {
                table: table.into(),
                action: "select".into(),
                ..Query::default()
            },
        }
    }
    /// 执行带绑定参数的查询。
    pub async fn query(&self, statement: SqlStatement) -> Result<RowSet, ReplicaError> {
        let db = self.client.replica_for(self.generation).await?;
        Ok(db.replica.query(vec![statement]).await?.remove(0))
    }
    /// 批量读写，所有操作在同一事务提交。
    pub async fn transaction(
        &self,
        mut steps: Vec<Step>,
    ) -> Result<crate::WriteResult, ReplicaError> {
        let db = self.client.replica_for(self.generation).await?;
        db.transport.bind_steps(&mut steps);
        Ok(db
            .replica
            .write_rows(steps, CancellationToken::new())
            .await?
            .1)
    }
}

pub struct RowQuery<'a> {
    client: &'a PebbleClient,
    generation: u64,
    query: Query,
}
impl RowQuery<'_> {
    /// 选择返回字段，星号表示全部字段。
    pub fn select(mut self, columns: impl Into<String>) -> Self {
        self.query.columns = Some(columns.into());
        self
    }
    /// 批量添加记录。
    pub fn insert(mut self, rows: Vec<Map<String, Value>>) -> Self {
        self.query.action = "insert".into();
        self.query.values = rows;
        self
    }
    /// 按主键批量新增或更新。
    pub fn upsert(mut self, rows: Vec<Map<String, Value>>) -> Self {
        self.query.action = "upsert".into();
        self.query.values = rows;
        self
    }
    /// 按条件修改。
    pub fn update(mut self, row: Map<String, Value>) -> Self {
        self.query.action = "update".into();
        self.query.values = vec![row];
        self
    }
    /// 按条件删除。
    pub fn delete(mut self) -> Self {
        self.query.action = "delete".into();
        self
    }
    /// 添加组合过滤条件。
    pub fn filter(mut self, filter: Filter) -> Self {
        self.query.filters.push(filter);
        self
    }
    /// 匹配指定值。
    pub fn eq(self, field: impl Into<String>, value: impl Into<Value>) -> Self {
        self.filter(Filter::compare(field, "eq", value))
    }
    /// 指定排序。
    pub fn order(mut self, field: impl Into<String>, direction: Direction) -> Self {
        self.query
            .order
            .push(Order::new(field, matches!(direction, Direction::Asc)));
        self
    }
    /// 限制条数。
    pub fn limit(mut self, count: u32) -> Self {
        self.query.limit = Some(count);
        self
    }
    /// 要求结果恰好为一行。
    pub fn single(mut self) -> Self {
        self.query.cardinality = Some(Cardinality { min: 1, max: 1 });
        self
    }
    /// 观察当前结果及后续变化。
    pub async fn watch(mut self) -> Result<crate::Observation, ReplicaError> {
        let db = self.client.replica_for(self.generation).await?;
        db.transport.bind_query(&mut self.query);
        db.replica.watch(vec![self.query.read()?])
    }
    /// 执行查询或写入。
    pub async fn execute(mut self) -> Result<RowSet, ReplicaError> {
        let db = self.client.replica_for(self.generation).await?;
        db.transport.bind_query(&mut self.query);
        if self.query.action == "select" {
            let cardinality = self.query.cardinality;
            let rows = db.replica.query(vec![self.query.read()?]).await?.remove(0);
            if let Some(rule) = cardinality {
                rule.check(rows.rows.len())?;
            }
            return Ok(rows);
        }
        let (_, mut write) = db
            .replica
            .write_rows(vec![Step::Query(self.query)], CancellationToken::new())
            .await?;
        Ok(write.results.remove(0))
    }
}
