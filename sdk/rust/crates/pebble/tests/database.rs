use pebble::{CancellationToken, Database, Error, SqlStatement, Value};
use std::time::Duration;
use tempfile::TempDir;

fn sql(sql: &str) -> SqlStatement {
    SqlStatement {
        sql: sql.into(),
        arguments: vec![],
    }
}

async fn open() -> (TempDir, Database) {
    let dir = tempfile::tempdir().unwrap();
    let db = Database::open(dir.path().join("db.sqlite"), "dev:alice".into())
        .await
        .unwrap();
    (dir, db)
}

#[tokio::test]
async fn typed_rows_and_atomic_batches_survive_reopen() {
    let (dir, db) = open().await;
    let token = CancellationToken::new();
    db.write_transaction(
        vec![
            sql("CREATE TABLE todos (id INTEGER PRIMARY KEY, title TEXT NOT NULL, body BLOB)"),
            sql("CREATE TABLE events (title TEXT NOT NULL)"),
        ],
        token.clone(),
    )
    .await
    .unwrap();

    let inserted = db
        .write_transaction(
            vec![
                SqlStatement {
                    sql: "INSERT INTO todos VALUES (?, ?, ?) RETURNING id, title, body".into(),
                    arguments: vec![
                        Value::Integer(i64::MAX),
                        Value::Text("飞行 ✈".into()),
                        Value::Blob(vec![0, 255]),
                    ],
                },
                sql("INSERT INTO events VALUES ('added')"),
            ],
            token.clone(),
        )
        .await
        .unwrap();
    assert_eq!(inserted.changed_rows, 2);
    assert_eq!(
        inserted.results[0].rows[0],
        vec![
            Value::Integer(i64::MAX),
            Value::Text("飞行 ✈".into()),
            Value::Blob(vec![0, 255])
        ]
    );

    assert!(db
        .write_transaction(
            vec![
                sql("DELETE FROM todos"),
                sql("INSERT INTO events VALUES (NULL)"),
            ],
            token.clone()
        )
        .await
        .is_err());
    drop(db);

    let db = Database::open(dir.path().join("db.sqlite"), "dev:alice".into())
        .await
        .unwrap();
    let snapshot = db
        .read_snapshot(
            vec![
                sql("SELECT id,body FROM todos"),
                sql("SELECT title,NULL FROM events"),
            ],
            token,
        )
        .await
        .unwrap();
    assert_eq!(
        snapshot[0].rows[0],
        vec![Value::Integer(i64::MAX), Value::Blob(vec![0, 255])]
    );
    assert_eq!(
        snapshot[1].rows[0],
        vec![Value::Text("added".into()), Value::Null]
    );
    assert!(matches!(
        Database::open(dir.path().join("db.sqlite"), "dev:bob".into()).await,
        Err(Error::AccountMismatch)
    ));
}

#[tokio::test]
async fn read_paths_reject_writes_and_existing_formats_are_untouched() {
    let dir = tempfile::tempdir().unwrap();
    let path = dir.path().join("legacy.sqlite");
    let legacy = rusqlite::Connection::open(&path).unwrap();
    legacy
        .execute("CREATE TABLE old (value INTEGER)", [])
        .unwrap();
    assert!(matches!(
        Database::open(path, "dev:alice".into()).await,
        Err(Error::UnsupportedFormat)
    ));
    assert_eq!(
        legacy
            .query_row("PRAGMA user_version", [], |row| row.get::<_, i64>(0))
            .unwrap(),
        0
    );

    let (_dir, db) = open().await;
    let token = CancellationToken::new();
    db.write_transaction(vec![sql("CREATE TABLE todos (id INTEGER)")], token.clone())
        .await
        .unwrap();
    for input in [
        "INSERT INTO todos VALUES (1) RETURNING id",
        "SELECT owner FROM _PEBBLE_OWNER",
        "SELECT 1; SELECT 2",
        "PRAGMA journal_mode",
    ] {
        assert!(
            db.query(sql(input), token.clone()).await.is_err(),
            "{input}"
        );
    }
    for input in [
        "COMMIT",
        "DROP TABLE _Pebble_owner",
        "ATTACH ':memory:' AS other",
    ] {
        assert!(
            db.write_transaction(vec![sql(input)], token.clone())
                .await
                .is_err(),
            "{input}"
        );
    }
    assert!(db
        .query(sql("SELECT id FROM todos"), token)
        .await
        .unwrap()
        .rows
        .is_empty());
}

#[tokio::test]
async fn shared_observations_follow_commits_and_stop_with_their_handle() {
    let (dir, db) = open().await;
    let token = CancellationToken::new();
    db.write_transaction(
        vec![
            sql("CREATE TABLE todos (id INTEGER)"),
            sql("CREATE TABLE tags (id INTEGER)"),
            sql("CREATE VIEW current_todos AS SELECT id FROM todos"),
        ],
        token.clone(),
    )
    .await
    .unwrap();

    let statements = vec![sql("SELECT id FROM current_todos ORDER BY id")];
    let first = db.watch(statements.clone()).unwrap();
    let peer = Database::open(dir.path().join("db.sqlite"), "dev:alice".into())
        .await
        .unwrap();
    let second = peer.watch(statements).unwrap();
    let initial = first.next().await.unwrap().unwrap();
    assert!(initial[0].rows.is_empty());
    assert!(std::sync::Arc::ptr_eq(
        &initial,
        &second.next().await.unwrap().unwrap()
    ));

    peer.write_transaction(vec![sql("INSERT INTO tags VALUES (1)")], token.clone())
        .await
        .unwrap();
    assert!(
        tokio::time::timeout(Duration::from_millis(60), first.next())
            .await
            .is_err()
    );

    peer.write_transaction(
        vec![
            sql("INSERT INTO todos VALUES (1)"),
            sql("INSERT INTO todos VALUES (2)"),
        ],
        token,
    )
    .await
    .unwrap();
    let next = tokio::time::timeout(Duration::from_secs(1), first.next())
        .await
        .unwrap()
        .unwrap()
        .unwrap();
    assert_eq!(
        next[0].rows,
        vec![vec![Value::Integer(1)], vec![Value::Integer(2)]]
    );
    assert!(std::sync::Arc::ptr_eq(
        &next,
        &second.next().await.unwrap().unwrap()
    ));

    db.close();
    assert!(first.next().await.unwrap().is_none());
    second.cancel();
    assert!(second.next().await.unwrap().is_none());
}

#[tokio::test]
async fn cancelling_a_long_read_preserves_the_connection() {
    let (_dir, db) = open().await;
    let token = CancellationToken::new();
    let cancellation = token.clone();
    tokio::spawn(async move {
        tokio::time::sleep(Duration::from_millis(20)).await;
        cancellation.cancel();
    });
    let long_sql = sql("WITH RECURSIVE items(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM items WHERE n<1000000000) SELECT sum(n) FROM items");
    let result = tokio::time::timeout(Duration::from_secs(2), db.query(long_sql, token))
        .await
        .unwrap();
    assert!(matches!(result, Err(Error::Cancelled)));
    assert_eq!(
        db.query(sql("SELECT 42"), CancellationToken::new())
            .await
            .unwrap()
            .rows[0],
        vec![Value::Integer(42)]
    );
}

#[tokio::test]
async fn local_schema_migration_upgrades_existing_rows() {
    let directory = tempfile::tempdir().unwrap();
    let path = directory.path().join("drafts.sqlite");
    let database = Database::open(path, "device".into()).await.unwrap();
    let v1 = serde_json::from_str(
        r#"{"version":1,"tables":[{"name":"drafts","columns":[{"name":"body","type":"text"}]}]}"#,
    )
    .unwrap();
    database.configure_local(v1).await.unwrap();
    database
        .write_transaction(
            vec![SqlStatement {
                sql: "INSERT INTO drafts VALUES('draft','saved')".into(),
                arguments: vec![],
            }],
            CancellationToken::new(),
        )
        .await
        .unwrap();
    let v2 = serde_json::from_str(r#"{"version":2,
        "tables":[{"name":"drafts","columns":[{"name":"body","type":"text"},{"name":"title","type":"text"}]}],
        "migrations":[{"to":2,"statements":["ALTER TABLE drafts ADD COLUMN title TEXT"]}]}"#).unwrap();
    database.configure_local(v2).await.unwrap();
    let rows = database
        .query(
            SqlStatement {
                sql: "SELECT body,title FROM drafts".into(),
                arguments: vec![],
            },
            CancellationToken::new(),
        )
        .await
        .unwrap();
    assert_eq!(
        rows.rows,
        vec![vec![Value::Text("saved".into()), Value::Null]]
    );
}
