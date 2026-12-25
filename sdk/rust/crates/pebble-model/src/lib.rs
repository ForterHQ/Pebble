//! 模型的值、字段和编辑基线。类型与存储引擎解耦，供客户端和绑定共用。
use serde::{de::DeserializeOwned, Serialize};
use serde_json::{Map, Value};
use std::marker::PhantomData;

pub type Fields = Map<String, Value>;

/// 持久化对象的表名、字段映射及主键。
pub trait Model: Serialize + DeserializeOwned + Send + Sync + 'static {
    const TABLE: &'static str;
    const JSON_FIELDS: &'static [&'static str] = &[];
    const BOOL_FIELDS: &'static [&'static str] = &[];
    const READ_ONLY: &'static [&'static str] = &[];
    fn id(&self) -> &str;
}

/// 只能与所属模型一起使用的列。
pub struct Field<M, T> {
    pub name: &'static str,
    marker: PhantomData<fn(M) -> T>,
}
impl<M, T> Field<M, T> {
    pub const fn new(name: &'static str) -> Self {
        Self {
            name,
            marker: PhantomData,
        }
    }
}
pub struct Predicate<M> {
    pub expression: Expression,
    marker: PhantomData<fn(M)>,
}

pub enum Expression {
    Compare(&'static str, &'static str, Value),
    And(Vec<Expression>),
    Or(Vec<Expression>),
}

impl<M, T: Into<Value>> Field<M, T> {
    fn compare(self, op: &'static str, value: Value) -> Predicate<M> {
        Predicate {
            expression: Expression::Compare(self.name, op, value),
            marker: PhantomData,
        }
    }
    /// 按字段的实际类型构建相等条件。
    pub fn eq(self, value: T) -> Predicate<M> {
        let value = value.into();
        self.compare(if value.is_null() { "is" } else { "eq" }, value)
    }
    /// 大于指定值。
    pub fn gt(self, value: T) -> Predicate<M> {
        self.compare("gt", value.into())
    }
    /// 小于指定值。
    pub fn lt(self, value: T) -> Predicate<M> {
        self.compare("lt", value.into())
    }
    /// 匹配字段为空的记录。
    pub fn is_null(self) -> Predicate<M> {
        self.compare("is", Value::Null)
    }
}
impl<M> Predicate<M> {
    /// 同时满足两个条件。
    pub fn and(self, other: Self) -> Self {
        Self {
            expression: Expression::And(vec![self.expression, other.expression]),
            marker: PhantomData,
        }
    }
    /// 满足任一条件。
    pub fn or(self, other: Self) -> Self {
        Self {
            expression: Expression::Or(vec![self.expression, other.expression]),
            marker: PhantomData,
        }
    }
}

/// 保留缺失、显式空值和有值之间的区别，只比较被编辑的字段。
pub fn changes(original: &Fields, mut edited: Fields) -> (Fields, Fields) {
    edited.retain(|name, value| original.get(name) != Some(value));
    let expected = edited
        .keys()
        .filter_map(|name| original.get(name).map(|v| (name.clone(), v.clone())))
        .collect();
    (edited, expected)
}

/// 把上一份可见数据限定到本次实际修改的字段。
pub fn guard_fields(original: &Fields, edited: &Fields, files: &[&str]) -> Fields {
    original
        .iter()
        .filter(|(name, _)| edited.contains_key(*name) && !files.contains(&name.as_str()))
        .map(|(name, v)| (name.clone(), v.clone()))
        .collect()
}

#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    fn changes_distinguish_missing_and_null() {
        let old = serde_json::json!({"n":null,"keep":1,"other":true});
        let next = serde_json::json!({"n":null,"keep":2,"new":null});
        let (diff, expected) = changes(old.as_object().unwrap(), next.as_object().unwrap().clone());
        assert_eq!(
            Value::Object(diff),
            serde_json::json!({"keep":2,"new":null})
        );
        assert_eq!(Value::Object(expected), serde_json::json!({"keep":1}));
    }
}
