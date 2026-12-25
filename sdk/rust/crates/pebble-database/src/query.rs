//! 跨平台查询计划与参数化 SQL 编译。

use crate::{Error, Result, SqlStatement, Value};
use serde::Deserialize;
use serde_json::{Map, Value as Json};

#[derive(Clone, Deserialize, Default)]
pub struct Query {
    pub table: String,
    pub action: String,
    #[serde(default)]
    pub columns: Option<String>,
    #[serde(default)]
    pub filters: Vec<Filter>,
    #[serde(default)]
    pub order: Vec<Order>,
    pub limit: Option<u32>,
    pub offset: Option<u32>,
    pub cardinality: Option<Cardinality>,
    pub count: Option<bool>,
    #[serde(default)]
    pub model: bool,
    #[serde(default)]
    pub blobs: Vec<String>,
    #[serde(default)]
    pub merge_relations: Vec<String>,
    pub aggregate: Option<String>,
    pub membership: Option<Membership>,
    pub reference: Option<Reference>,
    #[serde(default)]
    pub relation_counts: Vec<RelationCount>,
    #[serde(default)]
    pub expected: Map<String, Json>,
    #[serde(default)]
    pub increments: Map<String, Json>,
    #[serde(default)]
    pub relations: std::sync::Arc<[Relation]>,

    #[serde(default)]
    pub values: Vec<Map<String, Json>>,
}

/// An inverse foreign key, optionally traversed through a join collection.
#[derive(Clone, Deserialize)]
pub struct RelationRoute {
    pub table: String,
    pub owner_field: String,
    pub target_field: Option<String>,
}

/// Restricts a target query to the visible relations of one owner.
#[derive(Clone, Deserialize)]
pub struct Membership {
    pub owner_table: String,
    pub owner_id: String,
    pub route: RelationRoute,
}

/// Selects the visible target of an owner's single foreign key.
#[derive(Clone, Deserialize)]
pub struct Reference {
    pub owner_table: String,
    pub owner_id: String,
    pub field: String,
}

/// Projects a count alongside a model without returning any related rows.
#[derive(Clone, Deserialize)]
pub struct RelationCount {
    pub name: String,
    pub target_table: String,
    pub route: RelationRoute,
}

impl RelationRoute {
    fn columns(
        &self,
        owner: &str,
        target: &str,
        catalog: &[Relation],
    ) -> Result<(String, String, Option<String>)> {
        let link = |field: &str, to: &str| {
            catalog
                .iter()
                .any(|r| r.source == self.table && r.field == field && r.target == to && !r.array)
        };
        if !link(&self.owner_field, owner)
            || self
                .target_field
                .as_ref()
                .map_or(self.table != target, |f| !link(f, target))
        {
            return Err(invalid("关联路径必须使用已声明的单关联字段"));
        }
        Ok((
            identifier(&self.table)?,
            identifier(&self.owner_field)?,
            self.target_field.as_deref().map(identifier).transpose()?,
        ))
    }
}

#[derive(Clone, Deserialize)]
pub struct Relation {
    pub name: String,
    pub source: String,
    pub field: String,
    pub target: String,
    pub array: bool,
    #[serde(skip)]
    pub target_columns: Vec<RelationColumn>,
}

#[derive(Clone, Deserialize)]
pub struct RelationColumn {
    pub name: String,
    pub kind: String,
}

fn projection(input: &str) -> Result<Vec<&str>> {
    let mut depth = 0i32;
    let mut start = 0;
    let mut parts = Vec::new();
    for (index, character) in input.char_indices() {
        match character {
            '(' => depth += 1,
            ')' => depth -= 1,
            ',' if depth == 0 => {
                parts.push(input[start..index].trim());
                start = index + 1;
            }
            _ => {}
        }
        if !(0..=6).contains(&depth) {
            return Err(invalid("关联选择的括号未配对或嵌套超过六层"));
        }
    }
    if depth != 0 {
        return Err(invalid("关联选择的括号未配对"));
    }
    parts.push(input[start..].trim());
    Ok(parts)
}

fn nested_projection(
    table: &str,
    alias: &str,
    input: &str,
    catalog: &[Relation],
    columns: Option<&[RelationColumn]>,
    level: usize,
) -> Result<Vec<(String, String, bool)>> {
    let mut fields = Vec::new();
    for part in projection(input)? {
        if let Some((name, children)) = part.split_once('(') {
            let name = name.trim();
            let children = children
                .strip_suffix(')')
                .ok_or_else(|| invalid("关联选择缺少右括号"))?;
            let relation = catalog
                .iter()
                .find(|relation| relation.source == table && relation.name == name)
                .ok_or_else(|| invalid(format!("关联未声明：{table}.{name}")))?;
            let related = identifier(&relation.target)?;
            let field = identifier(&relation.field)?;
            let next = format!("r{level}");
            let objects = nested_projection(
                &relation.target,
                &next,
                children,
                catalog,
                Some(&relation.target_columns),
                level + 1,
            )?;
            let fields_sql = objects
                .into_iter()
                .map(|(child, value, is_json)| {
                    identifier(&child)?;
                    Ok(format!(
                        "'{child}',{}",
                        if is_json {
                            format!("json({value})")
                        } else {
                            value
                        }
                    ))
                })
                .collect::<Result<Vec<_>>>()?
                .join(",");
            let object = format!("json_object({fields_sql})");
            let expression = if relation.array {
                format!(
                    "(SELECT json_group_array(json(item)) FROM (
                         SELECT {object} AS item FROM json_each({alias}.{field}) AS links
                         JOIN {related} AS {next} ON {next}.id=links.value ORDER BY links.key))"
                )
            } else {
                format!(
                    "(SELECT {object} FROM {related} AS {next} WHERE {next}.id={alias}.{field})"
                )
            };
            fields.push((name.to_owned(), expression, true));
        } else if part == "*" {
            if let Some(columns) = columns {
                for column in columns {
                    fields.push((
                        column.name.clone(),
                        format!("{alias}.{}", identifier(&column.name)?),
                        column.kind == "json",
                    ));
                }
            } else {
                fields.push(("*".into(), format!("{alias}.*"), false));
            }
        } else {
            let expression = format!("{alias}.{}", identifier(part)?);
            let is_json = columns.is_some_and(|columns| {
                columns
                    .iter()
                    .any(|column| column.name == part && column.kind == "json")
            });
            if let Some(columns) = columns {
                if !columns.iter().any(|column| column.name == part) {
                    return Err(invalid(format!("关联字段未声明：{table}.{part}")));
                }
            }
            fields.push((part.to_owned(), expression, is_json));
        }
    }
    Ok(fields)
}

#[derive(Clone, Copy, Deserialize)]
pub struct Cardinality {
    pub min: usize,
    pub max: usize,
}

impl Cardinality {
    pub fn check(self, count: usize) -> Result<()> {
        if (self.min..=self.max).contains(&count) {
            Ok(())
        } else {
            Err(invalid(format!("返回行数与要求不符（实际 {count} 行）")))
        }
    }
}

#[derive(Clone, Deserialize)]
pub struct Filter {
    op: String,
    field: Option<String>,
    value: Option<Json>,
    #[serde(default)]
    children: Vec<Filter>,
}

#[derive(Clone, Deserialize)]
pub struct Order {
    field: String,
    ascending: bool,
    nulls_first: Option<bool>,
}

pub fn identifier(name: &str) -> Result<String> {
    if name.is_empty()
        || name.to_ascii_lowercase().starts_with("_pebble_")
        || !name.as_bytes()[0].is_ascii_alphabetic()
        || !name.bytes().all(|b| b.is_ascii_alphanumeric() || b == b'_')
    {
        return Err(invalid(format!("无效的表名或列名：{name}")));
    }
    Ok(format!("\"{name}\""))
}

fn invalid(message: impl Into<String>) -> Error {
    Error::InvalidArgument(message.into())
}

fn scalar(value: Json) -> Result<Value> {
    Ok(match value {
        Json::Null => Value::Null,
        Json::Bool(value) => Value::Integer(i64::from(value)),
        Json::Number(value) => {
            if let Some(value) = value.as_i64() {
                Value::Integer(value)
            } else if value.is_u64() {
                return Err(invalid("整数超出 SQLite 的存储范围"));
            } else {
                Value::Real(
                    value
                        .as_f64()
                        .filter(|x| x.is_finite())
                        .ok_or_else(|| invalid("数字格式无效"))?,
                )
            }
        }
        Json::String(value) => Value::Text(value),
        value => Value::Text(value.to_string()),
    })
}

fn bind_value(value: Json, blob: bool) -> Result<Value> {
    if !blob || value.is_null() {
        return scalar(value);
    }
    use base64::Engine;
    let encoded = value
        .as_str()
        .ok_or_else(|| invalid("二进制字段需要 Data"))?;
    base64::engine::general_purpose::STANDARD
        .decode(encoded)
        .map(Value::Blob)
        .map_err(|_| invalid("二进制字段编码无效"))
}

fn filter_sql(
    filter: Filter,
    args: &mut Vec<Value>,
    depth: usize,
    table: &str,
    alias: &str,
    catalog: &[Relation],
    blobs: &[String],
) -> Result<String> {
    if depth > 16 {
        return Err(invalid("筛选条件嵌套过深"));
    }
    let op = filter.op.as_str();
    if matches!(op, "and" | "or" | "not") {
        if filter.children.is_empty() || (op == "not" && filter.children.len() != 1) {
            return Err(invalid("筛选分组为空或取反参数数量无效"));
        }
        let parts = filter
            .children
            .into_iter()
            .map(|child| filter_sql(child, args, depth + 1, table, alias, catalog, blobs))
            .collect::<Result<Vec<_>>>()?;
        return Ok(if op == "not" {
            format!("NOT ({})", parts[0])
        } else {
            format!(
                "({})",
                parts.join(if op == "and" { " AND " } else { " OR " })
            )
        });
    }
    let field = identifier(
        filter
            .field
            .as_deref()
            .ok_or_else(|| invalid("缺少筛选字段"))?,
    )?;
    let blob = filter
        .field
        .as_ref()
        .is_some_and(|name| blobs.contains(name));
    let field = format!("{alias}.{field}");
    if op == "related" {
        let relation = catalog
            .iter()
            .find(|r| r.source == table && Some(&r.name) == filter.field.as_ref())
            .ok_or_else(|| invalid("关联筛选引用了未声明的字段"))?;
        let name = identifier(&relation.target)?;
        let next = format!("linked{depth}");
        let pred = filter_sql(
            Filter::and(filter.children),
            args,
            depth + 1,
            &relation.target,
            &next,
            catalog,
            &[],
        )?;
        let link = if relation.array {
            format!("{next}.id IN (SELECT value FROM json_each({field}))")
        } else {
            format!("{next}.id={field}")
        };
        return Ok(format!(
            "EXISTS(SELECT 1 FROM {name} AS {next} WHERE {link} AND ({pred}))"
        ));
    }
    let value = filter.value.unwrap_or(Json::Null);
    let sql = match op {
        "ids" => {
            args.push(scalar(value)?);
            return Ok(format!("{field} IN (SELECT value FROM json_each(?))"));
        }
        "in" => {
            let Json::Array(values) = value else {
                return Err(invalid("in 需要数组"));
            };
            if values.is_empty() {
                return Ok("0".into());
            }
            let placeholders = vec!["?"; values.len()].join(", ");
            for value in values {
                args.push(bind_value(value, blob)?);
            }
            return Ok(format!("{field} IN ({placeholders})"));
        }
        "contains" | "overlaps" => {
            if !value.is_array() {
                return Err(invalid("数组筛选需要数组参数"));
            }
            args.push(scalar(value)?);
            let matches = format!("EXISTS (SELECT 1 FROM json_each({field}) item WHERE item.type = wanted.type AND item.value IS wanted.value)");
            return Ok(if op == "contains" {
                format!("NOT EXISTS (SELECT 1 FROM json_each(?) wanted WHERE NOT {matches})")
            } else {
                format!("EXISTS (SELECT 1 FROM json_each(?) wanted WHERE {matches})")
            });
        }
        "same" => "IS",
        "textContains" | "textPrefix" | "textSuffix" | "textContainsFolded" => {
            let Json::String(text) = value else {
                return Err(invalid("文本匹配需要字符串"));
            };
            if text.is_empty() {
                return Ok(format!("{field} IS NOT NULL"));
            }
            args.push(Value::Text(text.clone()));
            return Ok(match op {
                "textPrefix" => format!("instr({field},?) = 1"),
                "textSuffix" => {
                    args.push(Value::Text(text));
                    format!("substr({field},-length(?)) = ?")
                }
                "textContainsFolded" => format!("instr(lower({field}),lower(?)) > 0"),
                _ => format!("instr({field},?) > 0"),
            });
        }
        "eq" => "=",
        "neq" => "<>",
        "gt" => ">",
        "gte" => ">=",
        "lt" => "<",
        "lte" => "<=",
        "is" if value.is_null() || value.is_boolean() => "IS",
        "like" | "ilike" => {
            let Json::String(pattern) = value else {
                return Err(invalid("文本匹配需要字符串"));
            };
            if op == "ilike" {
                args.push(Value::Text(pattern));
                return Ok(format!("LOWER({field}) LIKE LOWER(?)"));
            }
            let mut glob = String::new();
            for character in pattern.chars() {
                match character {
                    '%' => glob.push('*'),
                    '_' => glob.push('?'),
                    '[' => glob.push_str("[[]"),
                    '*' => glob.push_str("[*]"),
                    '?' => glob.push_str("[?]"),
                    other => glob.push(other),
                }
            }
            args.push(Value::Text(glob));
            return Ok(format!("{field} GLOB ?"));
        }
        _ => return Err(invalid("未知筛选条件")),
    };
    args.push(bind_value(value, blob)?);
    Ok(format!("{field} {sql} ?"))
}

fn where_clause(
    filters: Vec<Filter>,
    args: &mut Vec<Value>,
    table: &str,
    catalog: &[Relation],
    blobs: &[String],
) -> Result<String> {
    if filters.is_empty() {
        return Ok(String::new());
    }
    let filters = filters
        .into_iter()
        .map(|filter| filter_sql(filter, args, 0, table, "root", catalog, blobs))
        .collect::<Result<Vec<_>>>()?;
    Ok(format!(" WHERE {}", filters.join(" AND ")))
}

impl Filter {
    /// 创建一个字段比较条件。
    pub fn compare(
        field: impl Into<String>,
        op: impl Into<String>,
        value: impl Into<Json>,
    ) -> Self {
        Self {
            op: op.into(),
            field: Some(field.into()),
            value: Some(value.into()),
            children: Vec::new(),
        }
    }
    /// 要求组内所有条件成立。
    pub fn and(children: Vec<Self>) -> Self {
        Self {
            op: "and".into(),
            field: None,
            value: None,
            children,
        }
    }
    /// 要求组内至少一个条件成立。
    pub fn or(children: Vec<Self>) -> Self {
        Self {
            op: "or".into(),
            field: None,
            value: None,
            children,
        }
    }
}

impl Order {
    /// 指定排序字段和方向。
    pub fn new(field: impl Into<String>, ascending: bool) -> Self {
        Self {
            field: field.into(),
            ascending,
            nulls_first: None,
        }
    }
}

impl Query {
    pub fn read(self) -> Result<SqlStatement> {
        if self.action != "select" {
            return Err(invalid("该语句需要在写事务中执行"));
        }
        let table = identifier(&self.table)?;
        let mut columns = if let Some(op) = self.aggregate.as_deref() {
            let field = identifier(
                self.columns
                    .as_deref()
                    .ok_or_else(|| invalid("缺少聚合字段"))?,
            )?;
            match op {
                "SUM" | "MIN" | "MAX" | "AVG" => format!("{op}(root.{field}) AS result"),
                "DISTINCT" => format!("DISTINCT root.{field}"),
                _ => return Err(invalid("不支持的聚合操作")),
            }
        } else if self.count == Some(true) {
            "COUNT(*) AS count".to_owned()
        } else {
            nested_projection(
                &self.table,
                "root",
                self.columns.as_deref().unwrap_or("*"),
                &self.relations,
                None,
                1,
            )?
            .into_iter()
            .map(|(name, expression, nested)| {
                if nested {
                    Ok(format!("{expression} AS {}", identifier(&name)?))
                } else {
                    Ok(expression)
                }
            })
            .collect::<Result<Vec<_>>>()?
            .join(", ")
        };
        if self.relation_counts.len() > 16 {
            return Err(invalid("每个查询最多预取 16 个关联计数"));
        }
        if self.count != Some(true) && self.aggregate.is_none() {
            for count in &self.relation_counts {
                let target = identifier(&count.target_table)?;
                identifier(&count.name)?;
                let name = format!("\"_pebble_relation_count_{}\"", count.name);
                let (edge, owner, member) =
                    count
                        .route
                        .columns(&self.table, &count.target_table, &self.relations)?;
                let subquery = match member {
                    Some(member) => format!(
                        "SELECT count(DISTINCT edge.{member}) FROM {edge} AS edge
                         JOIN {target} AS member ON member.id=edge.{member} WHERE edge.{owner}=root.id"
                    ),
                    None => format!("SELECT count(*) FROM {edge} AS edge WHERE edge.{owner}=root.id"),
                };
                columns.push_str(&format!(", ({subquery}) AS {name}"));
            }
        }
        let mut arguments = Vec::new();
        let mut source = format!("{table} AS root");
        let mut membership_predicate = None;
        let mut membership_sort_key = None;
        if let Some(membership) = &self.membership {
            let owner_table = identifier(&membership.owner_table)?;
            let (edge, owner, member) =
                membership
                    .route
                    .columns(&membership.owner_table, &self.table, &self.relations)?;
            let predicate = if let Some(member) = member {
                source = format!("{edge} AS edge JOIN {table} AS root ON root.id=edge.{member}");
                let predicate = format!(
                    "edge.{owner}=? AND edge.id=(SELECT first_edge.id FROM {edge} AS first_edge
                        WHERE first_edge.{owner}=edge.{owner} AND first_edge.{member}=edge.{member}
                        ORDER BY first_edge.id LIMIT 1)"
                );
                membership_sort_key = Some(format!("edge.{member}"));
                predicate
            } else {
                format!("root.{owner}=?")
            };
            membership_predicate = Some(format!(
                "{predicate} AND EXISTS(SELECT 1 FROM {owner_table} AS owner WHERE owner.id=?)"
            ));
            arguments.extend([
                Value::Text(membership.owner_id.clone()),
                Value::Text(membership.owner_id.clone()),
            ]);
        }
        if let Some(reference) = &self.reference {
            if self.membership.is_some()
                || !self.relations.iter().any(|relation| {
                    relation.source == reference.owner_table
                        && relation.field == reference.field
                        && relation.target == self.table
                        && !relation.array
                })
            {
                return Err(invalid("需要已声明的单关联"));
            }
            let owner = identifier(&reference.owner_table)?;
            let field = identifier(&reference.field)?;
            membership_predicate =
                Some(format!("root.id=(SELECT {field} FROM {owner} WHERE id=?)"));
            arguments.push(Value::Text(reference.owner_id.clone()));
        }
        let mut filters = where_clause(
            self.filters,
            &mut arguments,
            &self.table,
            &self.relations,
            &self.blobs,
        )?;
        if let Some(relation_filter) = membership_predicate {
            if filters.is_empty() {
                filters = format!(" WHERE {relation_filter}");
            } else {
                filters.insert_str(" WHERE ".len(), &format!("{relation_filter} AND "));
            }
        }
        if self.count == Some(true) || self.aggregate.as_deref().is_some_and(|op| op != "DISTINCT")
        {
            let owner_required = if self.count == Some(true) {
                if let Some(link) = &self.membership {
                    let owner = identifier(&link.owner_table)?;
                    arguments.push(Value::Text(link.owner_id.clone()));
                    format!(" HAVING EXISTS(SELECT 1 FROM {owner} WHERE id=?)")
                } else {
                    String::new()
                }
            } else {
                String::new()
            };
            return Ok(SqlStatement {
                sql: format!("SELECT {columns} FROM {source}{filters}{owner_required}"),
                arguments,
            });
        }
        let mut order = Vec::new();
        let mut has_id = false;
        for key in self.order {
            has_id |= key.field == "id";
            let name = identifier(&key.field)?;
            let direction = if key.ascending { "ASC" } else { "DESC" };
            let nulls = match key.nulls_first {
                Some(true) => " NULLS FIRST",
                Some(false) => " NULLS LAST",
                None => "",
            };
            let order_field = if key.field == "id" {
                membership_sort_key
                    .clone()
                    .unwrap_or_else(|| format!("root.{name}"))
            } else {
                format!("root.{name}")
            };
            order.push(format!("{order_field} {direction}{nulls}"));
        }
        if (self.limit.is_some() || self.offset.is_some()) && !has_id {
            order.push(format!(
                "{} ASC",
                membership_sort_key.as_deref().unwrap_or("root.id")
            ));
        }
        let ordering = if order.is_empty() {
            String::new()
        } else {
            format!(" ORDER BY {}", order.join(", "))
        };
        let page = match (self.limit, self.offset) {
            (None, None) => String::new(),
            (limit, offset) => format!(
                " LIMIT {} OFFSET {}",
                limit.map(i64::from).unwrap_or(-1),
                offset.unwrap_or(0)
            ),
        };
        Ok(SqlStatement {
            sql: format!("SELECT {columns} FROM {source}{filters}{ordering}{page}"),
            arguments,
        })
    }

    pub fn target_ids(&self) -> Result<SqlStatement> {
        let mut query = self.clone();
        query.action = "select".into();
        for (name, value) in &self.expected {
            query
                .filters
                .push(Filter::compare(name, "same", value.clone()));
        }
        query.columns = Some("id".into());
        query.count = None;
        query.relation_counts.clear();
        if matches!(self.action.as_str(), "update" | "delete") && self.filters.is_empty() {
            return Err(invalid("更新和删除必须指定筛选条件"));
        }
        query.read()
    }

    pub fn rows_for_ids(&self, ids: &[String]) -> Result<SqlStatement> {
        let mut query = self.clone();
        query.action = "select".into();
        query.filters.clear();
        query.membership = None;
        query.reference = None;
        query.relation_counts.clear();
        query.count = None;
        query.order.clear();
        query.limit = None;
        query.offset = None;
        let mut statement = query.read()?;
        statement.sql.push_str(
            " JOIN json_each(?) AS requested ON requested.value=root.id ORDER BY requested.key",
        );
        statement
            .arguments
            .push(Value::Text(serde_json::json!(ids).to_string()));
        Ok(statement)
    }

    pub fn require_write_shape(&self) -> Result<()> {
        if self.reference.is_some() || self.membership.is_some() {
            return Err(invalid("请修改单关联字段或中间模型"));
        }
        if !matches!(
            self.action.as_str(),
            "insert" | "upsert" | "update" | "delete"
        ) || self.action != "delete" && self.values.is_empty()
            || self.action == "update"
                && (self.values.len() != 1
                    || self.values[0].is_empty() && self.increments.is_empty()
                    || self.values[0].contains_key("id"))
        {
            return Err(invalid("写入操作缺少记录或可修改字段"));
        }
        if matches!(self.action.as_str(), "update" | "delete") && self.filters.is_empty() {
            return Err(invalid("更新和删除必须指定筛选条件"));
        }
        if matches!(self.action.as_str(), "insert" | "upsert")
            && (!self.filters.is_empty()
                || !self.order.is_empty()
                || self.limit.is_some()
                || self.offset.is_some())
        {
            return Err(invalid("新增和 upsert 通过输入记录指定目标"));
        }
        Ok(())
    }

    pub fn record_id(&self, row: &mut Map<String, Json>) -> Result<String> {
        match row.remove("id") {
            Some(Json::String(id)) if !id.is_empty() && id.len() <= 255 && !id.contains('\0') => {
                Ok(id)
            }
            None if self.action == "insert" => {
                crate::new_record_id().map_err(|e| invalid(e.to_string()))
            }
            _ => Err(invalid("写入需要有效的记录 ID")),
        }
    }

    pub fn write(self) -> Result<Vec<SqlStatement>> {
        self.require_write_shape()?;
        let table = identifier(&self.table)?;
        let returning = if self.columns.is_some() || self.cardinality.is_some() {
            let fields = self
                .columns
                .as_deref()
                .unwrap_or("id")
                .split(',')
                .map(|field| {
                    let field = field.trim();
                    if field == "*" {
                        Ok("*".to_owned())
                    } else {
                        identifier(field)
                    }
                })
                .collect::<Result<Vec<_>>>()?;
            format!(" RETURNING {}", fields.join(", "))
        } else {
            String::new()
        };
        if matches!(self.action.as_str(), "delete" | "update") {
            let mut arguments = Vec::new();
            let mut mutation = if self.action == "delete" {
                format!("DELETE FROM {table}")
            } else {
                let mut sets = Vec::new();
                if !self.values[0].is_empty() {
                    sets.push(assignments(
                        self.values[0].clone(),
                        &mut arguments,
                        &self.blobs,
                    )?);
                }
                for (name, delta) in &self.increments {
                    if !delta.is_number() || name == "id" || self.values[0].contains_key(name) {
                        return Err(invalid("无效的递增字段"));
                    }
                    let key = identifier(name)?;
                    sets.push(format!("{key}={key}+?"));
                    arguments.push(scalar(delta.clone())?);
                }
                if sets.is_empty() {
                    return Err(invalid("必须提供可修改字段"));
                }
                let sets = sets.join(", ");
                format!("UPDATE {table} SET {sets}")
            };
            let mut targets = self.target_ids()?;
            arguments.append(&mut targets.arguments);
            mutation.push_str(&format!(" WHERE id IN ({}){returning}", targets.sql));
            return Ok(vec![SqlStatement {
                sql: mutation,
                arguments,
            }]);
        }
        self.values
            .into_iter()
            .map(|mut row| {
                match row.get("id") {
                    None if self.action == "insert" => {
                        row.insert(
                            "id".into(),
                            Json::String(
                                crate::new_record_id().map_err(|e| invalid(e.to_string()))?,
                            ),
                        );
                    }
                    Some(Json::String(id)) if !id.is_empty() => {}
                    _ => return Err(invalid("写入需要有效的记录 ID")),
                }
                let mut names = Vec::new();
                let mut arguments = Vec::new();
                for (key, value) in row {
                    names.push(identifier(&key)?);
                    arguments.push(bind_value(value, self.blobs.contains(&key))?);
                }
                let placeholders = vec!["?"; names.len()].join(", ");
                let conflict = if self.action == "upsert" {
                    let changes = names
                        .iter()
                        .filter(|name| *name != "\"id\"")
                        .map(|name| format!("{name}=excluded.{name}"))
                        .collect::<Vec<_>>();
                    if changes.is_empty() {
                        " ON CONFLICT(id) DO NOTHING".into()
                    } else {
                        format!(" ON CONFLICT(id) DO UPDATE SET {}", changes.join(", "))
                    }
                } else if self.action == "insert" {
                    String::new()
                } else {
                    return Err(invalid("未知写入操作"));
                };
                Ok(SqlStatement {
                    sql: format!(
                        "INSERT INTO {table} ({}) VALUES ({placeholders}){conflict}{returning}",
                        names.join(", ")
                    ),
                    arguments,
                })
            })
            .collect()
    }
}

fn assignments(
    fields: Map<String, Json>,
    arguments: &mut Vec<Value>,
    blobs: &[String],
) -> Result<String> {
    if fields.is_empty() || fields.contains_key("id") {
        return Err(invalid("必须提供可修改字段，记录 ID 不可修改"));
    }
    Ok(fields
        .into_iter()
        .map(|(key, value)| {
            arguments.push(bind_value(value, blobs.contains(&key))?);
            Ok(format!("{} = ?", identifier(&key)?))
        })
        .collect::<Result<Vec<_>>>()?
        .join(", "))
}

#[derive(Deserialize)]
pub struct LocalSchema {
    pub version: u32,
    pub tables: Vec<LocalTable>,
    #[serde(default)]
    pub migrations: Vec<LocalMigration>,
}

#[derive(Clone, Deserialize)]
pub struct LocalMigration {
    pub to: u32,
    #[serde(deserialize_with = "migration_sql")]
    pub statements: Vec<SqlStatement>,
}

fn migration_sql<'de, D: serde::Deserializer<'de>>(
    decoder: D,
) -> std::result::Result<Vec<SqlStatement>, D::Error> {
    Ok(Vec::<String>::deserialize(decoder)?
        .into_iter()
        .map(|sql| SqlStatement {
            sql,
            arguments: vec![],
        })
        .collect())
}

#[derive(Clone, Deserialize, serde::Serialize)]
pub struct LocalTable {
    pub name: String,
    pub columns: Vec<LocalColumn>,
    #[serde(default)]
    pub indexes: Vec<Vec<String>>,
}

#[derive(Clone, PartialEq, Deserialize, serde::Serialize)]
pub struct LocalColumn {
    pub name: String,
    #[serde(rename = "type")]
    pub kind: String,
    #[serde(default)]
    pub required: bool,
    pub default: Option<Json>,
    pub field_id: Option<String>,
    pub target: Option<String>,
    pub delete_rule: Option<String>,
}

impl LocalColumn {
    fn definition(&self) -> Result<String> {
        let key = identifier(&self.name)?;
        let kind = match self.kind.as_str() {
            "text" | "json" => "TEXT",
            "integer" | "bool" | "date" => "INTEGER",
            "real" => "REAL",
            "blob" => "BLOB",
            _ => return Err(invalid(format!("不支持的本地字段类型：{}", self.kind))),
        };
        let required = if self.required { " NOT NULL" } else { "" };
        let logical = match self.kind.as_str() {
            "json" => format!(" CHECK({key} IS NULL OR json_valid({key}))"),
            "bool" => format!(" CHECK({key} IN (0,1))"),
            _ => String::new(),
        };
        let value = self.default.clone().map(|value| {
            if self.kind == "json" {
                Json::String(value.to_string())
            } else {
                value
            }
        });
        let default = match value.map(scalar).transpose()? {
            None => String::new(),
            Some(Value::Null) => " DEFAULT NULL".to_owned(),
            Some(Value::Integer(value)) => format!(" DEFAULT {value}"),
            Some(Value::Real(value)) => format!(" DEFAULT {value}"),
            Some(Value::Text(text)) if !text.contains('\0') => {
                format!(" DEFAULT '{}'", text.replace('\'', "''"))
            }
            _ => return Err(invalid("不支持该默认值")),
        };

        Ok(format!("{key} {kind}{required}{default}{logical}"))
    }
}

impl LocalSchema {
    // 模型演进与元数据更新在同一个 SQLite 事务中完成。
    pub(crate) fn evolve(&self, tx: &rusqlite::Transaction<'_>, old: &[LocalTable]) -> Result<()> {
        for table in old {
            let next = self
                .tables
                .iter()
                .find(|t| t.name == table.name)
                .ok_or_else(|| invalid(format!("无法自动删除本地表 {}", table.name)))?;
            for index in 0..table.indexes.len() {
                let name = identifier(&format!("{}__idx_{}", table.name, index))?;
                tx.execute(&format!("DROP INDEX IF EXISTS {name}"), [])?;
            }
            for field in &table.columns {
                if field.target.is_some() {
                    let name = identifier(&format!("{}_{}_on_delete", table.name, field.name))?;
                    tx.execute(&format!("DROP TRIGGER IF EXISTS {name}"), [])?;
                }
            }
            let name = identifier(&table.name)?;
            for field in &table.columns {
                let next_field = next
                    .columns
                    .iter()
                    .find(|c| match field.field_id.as_deref() {
                        Some(id) if !id.is_empty() => c.field_id.as_deref() == Some(id),
                        _ => c.name == field.name,
                    })
                    .ok_or_else(|| {
                        invalid(format!(
                            "无法自动删除本地字段 {}.{}",
                            table.name, field.name
                        ))
                    })?;
                if next_field.kind != field.kind
                    || next_field.required != field.required
                    || next_field.default != field.default
                    || next_field.target != field.target
                {
                    return Err(invalid(format!(
                        "本地字段类型或约束发生破坏性变化：{}.{}",
                        table.name, field.name
                    )));
                }
                if next_field.name != field.name {
                    let before = identifier(&field.name)?;
                    let after = identifier(&next_field.name)?;
                    tx.execute(
                        &format!("ALTER TABLE {name} RENAME COLUMN {before} TO {after}"),
                        [],
                    )?;
                }
            }
            for field in &next.columns {
                if table.columns.iter().any(|c| {
                    c.name == field.name
                        || field
                            .field_id
                            .as_ref()
                            .is_some_and(|id| !id.is_empty() && c.field_id.as_ref() == Some(id))
                }) {
                    continue;
                }
                tx.execute(
                    &format!("ALTER TABLE {name} ADD COLUMN {}", field.definition()?),
                    [],
                )?;
            }
        }
        Ok(())
    }

    pub(crate) fn install_relations(&self, tx: &rusqlite::Transaction<'_>) -> Result<()> {
        for table in &self.tables {
            let source = identifier(&table.name)?;
            for column in &table.columns {
                let Some(target) = &column.target else {
                    continue;
                };
                if !self.tables.iter().any(|t| &t.name == target) {
                    return Err(invalid("关联目标未注册"));
                }
                let key = identifier(&column.name)?;
                let parent = identifier(target)?;
                let name = identifier(&format!("{}_{}_on_delete", table.name, column.name))?;
                let many = column.kind == "json";
                let matches = if many {
                    format!("EXISTS(SELECT 1 FROM json_each({source}.{key}) WHERE value=OLD.id)")
                } else {
                    format!("{key}=OLD.id")
                };
                let action = match column.delete_rule.as_deref().unwrap_or("nullify") {
                    "deny" => format!("SELECT RAISE(ABORT,'该对象仍被引用') WHERE EXISTS(SELECT 1 FROM {source} WHERE {matches})"),
                    "cascade" => format!("DELETE FROM {source} WHERE {matches}"),
                    "nullify" => {
                        let next = if many {format!("(SELECT json_group_array(value) FROM json_each({source}.{key}) WHERE value<>OLD.id)")} else {"NULL".to_owned()};
                        format!("UPDATE {source} SET {key}={next} WHERE {matches}")
                    }
                    _ => return Err(invalid("未知的关联删除规则"))
                };
                tx.execute_batch(&format!("CREATE TRIGGER IF NOT EXISTS {name} AFTER DELETE ON {parent} BEGIN {action}; END;"))?;
            }
        }
        Ok(())
    }

    pub fn statements(&self) -> Result<Vec<SqlStatement>> {
        if self.version == 0 {
            return Err(invalid("本地 Schema 版本从 1 开始"));
        }
        let mut seen = std::collections::HashSet::new();
        let mut statements = Vec::new();
        for table in &self.tables {
            let name = identifier(&table.name)?;
            if !seen.insert(table.name.to_ascii_lowercase()) {
                return Err(invalid("本地表名重复"));
            }
            let mut fields = vec!["id TEXT PRIMARY KEY NOT NULL".to_owned()];
            let mut columns = std::collections::HashSet::from(["id".to_owned()]);
            for column in &table.columns {
                if !columns.insert(column.name.to_ascii_lowercase()) {
                    return Err(invalid("本地字段名重复"));
                }
                fields.push(column.definition()?);
            }
            statements.push(SqlStatement {
                sql: format!(
                    "CREATE TABLE IF NOT EXISTS {name} ({}) STRICT",
                    fields.join(", ")
                ),
                arguments: vec![],
            });
            for (index, columns) in table.indexes.iter().enumerate() {
                if columns.is_empty() {
                    return Err(invalid("索引必须至少包含一个字段"));
                }
                let fields = columns
                    .iter()
                    .map(|field| {
                        if !columns.contains(&field.to_ascii_lowercase()) {
                            return Err(invalid("索引字段不存在"));
                        }
                        identifier(field)
                    })
                    .collect::<Result<Vec<_>>>()?
                    .join(", ");
                let index = identifier(&format!("{}__idx_{}", table.name, index))?;
                statements.push(SqlStatement {
                    sql: format!("CREATE INDEX IF NOT EXISTS {index} ON {name} ({fields})"),
                    arguments: vec![],
                });
            }
        }
        Ok(statements)
    }
}

pub enum Step {
    Sql(SqlStatement),
    Query(Query),
}
