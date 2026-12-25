use pebble::{Field, Model};
use serde::{Deserialize, Serialize};

#[derive(Clone, Default, Serialize, Deserialize)]
struct Note {
    id: String,
    #[serde(rename = "title")]
    field_title: Option<String>,
    #[serde(rename = "done")]
    field_done: Option<bool>,
    #[serde(rename = "labels")]
    field_labels: Option<Vec<String>>,
}
impl Model for Note {
    const TABLE: &'static str = "notes";
    const BOOL_FIELDS: &'static [&'static str] = &["done"];
    const JSON_FIELDS: &'static [&'static str] = &["labels"];
    fn id(&self) -> &str {
        &self.id
    }
}
impl Note {
    const FIELD_DONE: Field<Self, bool> = Field::new("done");
}

use pebble::{query::LocalSchema, Database, ModelDatabase};
use serde_json::json;

#[tokio::test]
async fn object_edits_are_atomic() {
    let directory = tempfile::tempdir().unwrap();
    let db = Database::open(directory.path().join("models.sqlite"), "test".into())
        .await
        .unwrap();
    let schema: LocalSchema = serde_json::from_value(json!({
        "version":1,
        "tables":[{"name":"notes","columns":[
            {"name":"title","type":"text","field_id":"a"},
            {"name":"done","type":"bool"},
            {"name":"labels","type":"json"}
        ]}]
    }))
    .unwrap();
    db.configure_local(schema).await.unwrap();
    let models = ModelDatabase::local(&db);
    let observer = models
        .from::<Note>()
        .filter(Note::FIELD_DONE.eq(false))
        .watch()
        .await
        .unwrap();
    assert!(observer.next().await.unwrap().unwrap().is_empty());
    let original = models
        .insert(&Note {
            field_title: Some("first".to_owned()),
            field_done: Some(false),
            field_labels: Some(vec!["work".into()]),
            ..Default::default()
        })
        .await
        .unwrap();
    assert_eq!(observer.next().await.unwrap().unwrap()[0].id, original.id);
    observer.cancel();
    let edited = models
        .update(&original, |note| note.field_title = Some("changed".into()))
        .await
        .unwrap();
    let result = models
        .transaction(|tx| {
            tx.insert(&Note::default())?;
            tx.update(
                &original,
                &Note {
                    field_title: Some("stale".into()),
                    ..original.clone()
                },
            )
        })
        .await;
    assert!(result.is_err());
    let rows = models.from::<Note>().fetch().await.unwrap();
    assert_eq!(rows.len(), 1);
    assert_eq!(rows[0].field_title, edited.field_title);
    assert_eq!(rows[0].field_labels, Some(vec!["work".into()]));
    let schema: LocalSchema = serde_json::from_value(
        json!({"version":1,"tables":[{"name":"notes","indexes":[["subject"]],"columns":[
        {"name":"subject","type":"text","field_id":"a"},{"name":"done","type":"bool"},
        {"name":"labels","type":"json"},{"name":"extra","type":"integer"}]}]}),
    )
    .unwrap();
    db.configure_local(schema).await.unwrap();
    let renamed = models.get::<Renamed>(&original.id).await.unwrap().unwrap();
    assert_eq!(renamed.subject, edited.field_title);
    models.delete(&renamed).await.unwrap();
}

#[derive(Serialize, Deserialize)]
struct Renamed {
    id: String,
    subject: Option<String>,
}
impl Model for Renamed {
    const TABLE: &'static str = "notes";
    fn id(&self) -> &str {
        &self.id
    }
}
