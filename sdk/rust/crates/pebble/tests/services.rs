use pebble::service::{ApiError, Client, Config, Operation};
use pebble::sync::{
    Action, Change, Counter, Frame, Mutation, ProfilePolicy, Replica, ReplicaError, StreamRequest,
    Transport, Upload,
};
use serde_json::{json, Value};

#[tokio::test]
#[ignore = "requires a disposable Pebble service with anonymous login, rust.echo and rust_notes"]
async fn real_server_auth_profiles_and_cloud_methods() {
    let endpoint = std::env::var("PEBBLE_RUST_TEST_ENDPOINT").unwrap();
    let client = Client::new(
        Config {
            endpoint,
            environment: "development".into(),
            user_agent: "PebbleRustTest/1.0".into(),
            accept_language: "en".into(),
            allow_insecure_http: true,
        },
        br#"{"device_id":"584daf58-6a47-4e2a-bfd8-b1cc631fdb5c","device_platform":"test"}"#,
    )
    .unwrap();
    let methods = client.call(Operation::Methods, b"").await.unwrap();
    assert_eq!(parse(&methods)["mode"], "development");
    assert!(matches!(
        client.call(Operation::Me, b"").await,
        Err(ApiError::Http { ref code, status: 401, .. }) if code == "AUTH_REQUIRED"
    ));
    let user = parse(&client.call(Operation::LoginAnonymously, b"").await.unwrap());
    let id = user["id"].as_str().unwrap();
    let mut exported = parse(&client.export_session().unwrap().unwrap());
    let token = exported["refresh_token"].clone();
    exported["expires_at"] = 0.into();
    client
        .restore_session(&serde_json::to_vec(&exported).unwrap())
        .unwrap();

    let me = || client.call(Operation::Me, b"");
    let (one, two, three) = tokio::join!(me(), me(), me());
    for response in [one, two, three] {
        assert_eq!(parse(&response.unwrap())["id"], id);
    }
    let changed = parse(&client.export_session().unwrap().unwrap());
    assert_ne!(changed["refresh_token"], token);
    assert_eq!(user["id"], changed["record"]["id"]);

    let profile = client
        .call(Operation::UpdateProfile, br#"{"name":"Rust Mobile"}"#)
        .await
        .unwrap();
    assert_eq!(parse(&profile)["name"], "Rust Mobile");
    let lookup = serde_json::to_vec(&json!({"id": id})).unwrap();
    let display = client.call(Operation::User, &lookup).await.unwrap();
    assert_eq!(parse(&display)["name"], "Rust Mobile");
    let batch_lookup = serde_json::to_vec(&json!({"users": [{"id": id}]})).unwrap();
    let profiles = client.call(Operation::Users, &batch_lookup).await.unwrap();
    assert!(parse(&profiles).to_string().contains("Rust Mobile"));

    let functions = client.call(Operation::ListFunctions, b"").await.unwrap();
    assert!(parse(&functions)
        .as_array()
        .unwrap()
        .iter()
        .any(|m| m["name"] == "rust.echo"));
    let call = br#"{"name":"rust.echo","input":{"q":"abc"}}"#;
    let echo = parse(&client.call(Operation::InvokeFunction, call).await.unwrap());
    assert_eq!(echo, json!({"q": "abc", "user": id}));
    let invalid = br#"{"name":"rust.echo","input":{"q":7}}"#;
    assert!(
        matches!(client.call(Operation::InvokeFunction, invalid).await,
        Err(ApiError::Http { fields_json, .. }) if parse(fields_json.as_bytes())[0]["path"] == "q")
    );

    if let Some(path) = std::env::var_os("PEBBLE_RUST_TEST_AVATAR") {
        let jpeg = std::fs::read(path).unwrap();
        let updated = parse(&client.upload_avatar(&jpeg).await.unwrap());
        assert!(updated["avatar"]
            .as_str()
            .is_some_and(|name| !name.is_empty()));
        let downloaded = client.call(Operation::MyAvatar, b"").await.unwrap();
        assert!(downloaded.starts_with(&[0xff, 0xd8]));
        let display = parse(&client.call(Operation::User, &lookup).await.unwrap());
        let request =
            serde_json::to_vec(&json!({"id": id, "version": display["avatarVersion"]})).unwrap();
        assert_eq!(
            client.call(Operation::UserAvatar, &request).await.unwrap(),
            downloaded
        );
    }

    let transport = Transport::new(client.clone()).unwrap();
    let client_id = "ed9f696117f447829b21a7099d0a8086".to_owned();
    let row_id = "rustsdk00000001";
    let upload = Upload {
        client_id: client_id.clone(),
        transaction: Counter(1),
        mutations: vec![Mutation {
            action: Action::Put,
            collection: "rust_notes".into(),
            row_id: row_id.into(),
            values: Some(json!({"title": "from Rust"}).as_object().unwrap().clone()),
            previous: None,
            preconditions: Default::default(),
            merge_relations: Vec::new(),
            metadata: None,
        }],
    };
    transport.upload(&upload).await.unwrap();
    transport.upload(&upload).await.unwrap();
    let barrier = transport
        .request_checkpoint(&client_id, Counter(1))
        .await
        .unwrap();
    let mut stream = transport
        .connect(&StreamRequest {
            client_id,
            ..Default::default()
        })
        .await
        .unwrap();
    tokio::time::timeout(std::time::Duration::from_secs(10), async {
        let mut replicated = 0;
        let mut pending = None;
        while let Some(frame) = stream.next_frame().await.unwrap() {
            match frame {
                Frame::Snapshot(snapshot) => pending = Some(snapshot.target),
                Frame::Delta(delta) => pending = Some(delta.target),
                Frame::Changes(page) => {
                    for value in page.operations {
                        if value.table == "rust_notes"
                            && value.row == row_id
                            && value.change == Change::Put
                        {
                            assert_eq!(parse(value.values.as_bytes())["title"], "from Rust");
                            replicated += 1;
                        }
                    }
                }
                Frame::Publish(target)
                    if pending.is_some_and(|checkpoint| {
                        checkpoint.revision == target.revision
                            && checkpoint
                                .accepted_write
                                .is_some_and(|value| value >= barrier)
                    }) =>
                {
                    assert_eq!(replicated, 1);
                    return;
                }
                _ => {}
            }
        }
        panic!("sync stream ended before publishing the written row");
    })
    .await
    .unwrap();

    let directory = tempfile::tempdir().unwrap();
    let database = directory.path().join("replica.sqlite");
    let replica = std::sync::Arc::new(Replica::open(database.clone(), &transport).await.unwrap());
    let profile_watch = replica
        .watch_profiles(transport.clone(), vec![id.to_owned()])
        .unwrap();
    assert!(profile_watch.next().await.unwrap().unwrap().is_empty());
    replica
        .profiles(
            &transport,
            vec![id.to_owned()],
            ProfilePolicy::RemoteAndStore,
        )
        .await
        .unwrap();
    let profile_snapshot =
        tokio::time::timeout(std::time::Duration::from_secs(2), profile_watch.next())
            .await
            .unwrap()
            .unwrap()
            .unwrap();
    assert_eq!(profile_snapshot[id]["name"], "Rust Mobile");
    drop(profile_watch);
    let replica_id = replica.client_id().to_owned();
    let mut connection = replica
        .connect(&transport, StreamRequest::default())
        .await
        .unwrap();
    assert!(replica
        .rows("rust_notes".into(), None, 50)
        .await
        .unwrap()
        .is_empty());
    tokio::time::timeout(std::time::Duration::from_secs(10), connection.update())
        .await
        .unwrap()
        .unwrap();
    let rows = replica.rows("rust_notes".into(), None, 50).await.unwrap();
    assert_eq!(rows.len(), 1);
    assert_eq!(rows[0].id, row_id);
    assert_eq!(parse(rows[0].values_json.as_bytes())["title"], "from Rust");
    let patch = Mutation {
        action: Action::Patch,
        values: Some(json!({"title": "updated"}).as_object().unwrap().clone()),
        ..upload.mutations[0].clone()
    };
    assert_eq!(replica.write(vec![patch]).await.unwrap(), Counter(1));
    let rows = replica.rows("rust_notes".into(), None, 50).await.unwrap();
    assert_eq!(parse(rows[0].values_json.as_bytes())["title"], "updated");
    drop(connection);
    drop(replica);

    let replica = Replica::open(database, &transport).await.unwrap();
    assert_eq!(replica.client_id(), replica_id);
    assert!(replica.publication().await.unwrap().is_some());
    let rows = replica.rows("rust_notes".into(), None, 50).await.unwrap();
    assert_eq!(parse(rows[0].values_json.as_bytes())["title"], "updated");
    let published = tokio::time::timeout(
        std::time::Duration::from_secs(10),
        replica.synchronize(&transport, Default::default()),
    )
    .await
    .unwrap()
    .unwrap();
    assert!(published
        .accepted_write
        .is_some_and(|value| value >= Counter(1)));
    assert!(replica.flush(&transport).await.unwrap().is_none());
    let rows = replica.rows("rust_notes".into(), None, 50).await.unwrap();
    assert_eq!(rows.len(), 1);
    assert_eq!(parse(rows[0].values_json.as_bytes())["title"], "updated");

    let rejected = Mutation {
        action: Action::Patch,
        values: Some(
            json!({"title": "invalid", "unknown": true})
                .as_object()
                .unwrap()
                .clone(),
        ),
        ..upload.mutations[0].clone()
    };
    let tx = replica.write(vec![rejected]).await.unwrap();
    assert_eq!(
        parse(
            replica.rows("rust_notes".into(), None, 50).await.unwrap()[0]
                .values_json
                .as_bytes()
        )["title"],
        "invalid"
    );
    assert!(replica.flush(&transport).await.unwrap().is_none());
    let failures = replica.upload_failures(1).await.unwrap();
    assert_eq!(failures[0].transaction, tx);
    assert_eq!(failures[0].code, "INVALID_FIELD");
    let rows = replica.rows("rust_notes".into(), None, 50).await.unwrap();
    assert_eq!(parse(rows[0].values_json.as_bytes())["title"], "updated");

    let previous = client.export_session().unwrap().unwrap();
    client.logout().await.unwrap();
    assert!(matches!(
        replica.rows("rust_notes".into(), None, 50).await,
        Err(ReplicaError::Service(ApiError::AccountMismatch))
    ));
    assert!(matches!(
        stream.next_frame().await,
        Err(ApiError::AccountMismatch)
    ));
    assert!(matches!(
        transport.upload(&upload).await,
        Err(ApiError::AccountMismatch)
    ));
    assert!(client.export_session().unwrap().is_none());
    client.restore_session(&previous).unwrap();
    assert!(matches!(client.call(Operation::Me, b"").await,
        Err(ApiError::Http { ref code, status: 401, .. }) if code == "SESSION_REVOKED"));
    assert!(client.export_session().unwrap().is_none());
}

fn parse(bytes: &[u8]) -> Value {
    serde_json::from_slice(bytes).unwrap()
}

fn development_client() -> Client {
    Client::new(
        Config {
            endpoint: "http://127.0.0.1:9".into(),
            environment: "development".into(),
            user_agent: "PebbleReplicaTest/1".into(),
            accept_language: "en".into(),
            allow_insecure_http: true,
        },
        b"{}",
    )
    .unwrap()
}

fn offline_session(client: &Client, id: &str) {
    let session = json!({
        "access_token": "local-fixture", "refresh_token": "refresh",
        "key_id": "fixture", "session_id": "session", "expires_at": 1,
        "signing_key": "MDEyMzQ1Njc4OTAxMjM0NTY3ODkwMTIzNDU2Nzg5MDE",
        "record": {"id": id, "collectionId": "users", "name": "Test", "account_type": "registered", "status": "active", "extra": {}}
    });
    client
        .restore_session(session.to_string().as_bytes())
        .unwrap();
}

fn sql(text: &str) -> pebble::SqlStatement {
    pebble::SqlStatement {
        sql: text.into(),
        arguments: vec![],
    }
}

#[tokio::test]
async fn projected_sql_transactions_watch_and_reopen() {
    use pebble::Value::Text;
    let client = development_client();
    offline_session(&client, "alice");
    let transport = Transport::new(client).unwrap();
    let dir = tempfile::tempdir().unwrap();
    let path = dir.path().join("replica.sqlite");
    let replica = Replica::open(path.clone(), &transport).await.unwrap();
    let schema = json!({"tables":[
        {"name":"todos","columns":[{"name":"title","type":"text"},{"name":"tags","type":"json"},
            {"name":"options","type":"text","logical_type":"enum_int_array"}]},
        {"name":"tags","columns":[{"name":"title","type":"text"}]}
    ]});
    replica
        .configure_schema(serde_json::from_value(schema).unwrap())
        .await
        .unwrap();
    let select = sql("SELECT title,tags,options FROM todos ORDER BY id");
    let observer = replica.watch(vec![select.clone()]).unwrap();
    assert!(observer.next().await.unwrap().unwrap()[0].rows.is_empty());

    let id = replica
        .write_sql(vec![
            sql("INSERT INTO tags VALUES('t1','label')"),
            sql(r#"INSERT INTO todos VALUES('a','first','["t1"]','[0,2]'),('b','second','[]',NULL)"#),
            sql("UPDATE todos SET title='changed' WHERE id='a'"),
            sql("DELETE FROM todos WHERE id='b'"),
        ])
        .await
        .unwrap();
    assert_eq!(id, Counter(1));
    let update = tokio::time::timeout(std::time::Duration::from_secs(2), observer.next())
        .await
        .unwrap()
        .unwrap()
        .unwrap();
    assert_eq!(
        update[0].rows,
        vec![vec![
            Text("changed".into()),
            Text(r#"["t1"]"#.into()),
            Text("[0,2]".into())
        ]]
    );
    assert!(replica
        .query(vec![sql("SELECT * FROM _pebble_replica_outbox")])
        .await
        .is_err());

    assert!(replica
        .write_sql(vec![
            sql("UPDATE todos SET title='should roll back' WHERE id='a'"),
            sql("UPDATE todos SET id='different' WHERE id='a'"),
        ])
        .await
        .is_err());
    assert_eq!(replica.query(vec![select.clone()]).await.unwrap(), *update);

    drop(replica);
    let reopened = Replica::open(path, &transport).await.unwrap();
    assert_eq!(reopened.query(vec![select]).await.unwrap(), *update);
    assert_eq!(
        reopened
            .write_sql(vec![sql("UPDATE todos SET title=title")])
            .await
            .unwrap(),
        Counter(0)
    );
    let upload = rusqlite::Connection::open(dir.path().join("replica.sqlite"))
        .unwrap()
        .query_row(
            "SELECT payload FROM _pebble_replica_outbox WHERE id=1",
            [],
            |r| r.get::<_, Vec<u8>>(0),
        )
        .unwrap();
    let payload = parse(&upload);
    assert_eq!(payload["mutations"].as_array().unwrap().len(), 5);
    assert_eq!(payload["mutations"][1]["values"]["tags"], r#"["t1"]"#);
    assert_eq!(payload["mutations"][1]["values"]["options"], json!([0, 2]));
    assert_eq!(payload["mutations"][2]["values"]["options"], json!([]));
}

#[tokio::test]
async fn imports_previous_replica_once_and_preserves_upload_identity() {
    let dir = tempfile::tempdir().unwrap();
    let old = dir.path().join("previous.sqlite");
    let target = dir.path().join("rust.sqlite");
    let fixture = rusqlite::Connection::open(&old).unwrap();
    fixture.execute_batch(r#"
        CREATE TABLE pebble_sync_identity(id,account,client_id);
        INSERT INTO pebble_sync_identity VALUES(1,'http://127.0.0.1:9|development|users:alice','abcdef0123456789abcdef0123456789');
        CREATE TABLE pebble_sync_state(id,requested,target);
        INSERT INTO pebble_sync_state VALUES(1,42,-1);
        CREATE TABLE pebble_sync_sync_settings(id,enabled);
        INSERT INTO pebble_sync_sync_settings VALUES(1,1);
        CREATE TABLE pebble_sync_visible_buckets(bucket,object_type,id,subkey,op_id,data);
        INSERT INTO pebble_sync_visible_buckets VALUES('mine','notes','n1','doc',1,'{"title":"published"}');
        CREATE TABLE pebble_sync_managed_schema(name,definition);
        CREATE TABLE pebble_sync_transactions(id INTEGER PRIMARY KEY AUTOINCREMENT);
        INSERT INTO pebble_sync_transactions VALUES(12);
        CREATE TABLE pebble_sync_crud(id,tx_id,kind,object_type,object_id,data,old_values,metadata);
        INSERT INTO pebble_sync_crud VALUES(5,12,'PATCH','notes','n1','{"title":"offline"}','{"title":"published"}',NULL);
        CREATE TABLE pebble_sync_uploaded(id,kind,object_type,object_id,data);
        INSERT INTO pebble_sync_uploaded VALUES(4,'PUT','notes','n0','{"title":"uploaded"}');
    "#).unwrap();
    let other = development_client();
    offline_session(&other, "other");
    let other = Transport::new(other).unwrap();
    assert!(
        Replica::open_importing(dir.path().join("other.sqlite"), Some(old.clone()), &other)
            .await
            .is_err()
    );

    let client = development_client();
    offline_session(&client, "alice");
    let transport = Transport::new(client).unwrap();
    let replica = Replica::open_importing(target.clone(), Some(old.clone()), &transport)
        .await
        .unwrap();
    assert!(replica.sync_enabled().await.unwrap());
    assert_eq!(replica.client_id(), "abcdef0123456789abcdef0123456789");
    let rows = replica.rows("notes".into(), None, 10).await.unwrap();
    assert_eq!(parse(rows[0].values_json.as_bytes())["title"], "uploaded");
    assert_eq!(parse(rows[1].values_json.as_bytes())["title"], "offline");
    let inspector = rusqlite::Connection::open(&target).unwrap();
    let payload = inspector
        .query_row(
            "SELECT payload FROM _pebble_replica_outbox WHERE uploaded=0",
            [],
            |r| r.get::<_, Vec<u8>>(0),
        )
        .unwrap();
    assert_eq!(parse(&payload)["transaction"], "12");
    assert_eq!(
        parse(&payload)["mutations"][0]["previous"]["title"],
        "published"
    );
    drop(replica);

    let reopened = Replica::open_importing(target, Some(old), &transport)
        .await
        .unwrap();
    reopened
        .mutate(Action::Put, "notes".into(), Some("n2".into()), None)
        .await
        .unwrap();
    let (count, max): (i64, i64) = inspector
        .query_row(
            "SELECT COUNT(*),MAX(id) FROM _pebble_replica_outbox",
            [],
            |row| Ok((row.get(0)?, row.get(1)?)),
        )
        .unwrap();
    assert_eq!((count, max), (3, 13));
    assert_eq!(
        fixture
            .query_row("SELECT COUNT(*) FROM pebble_sync_crud", [], |row| row
                .get::<_, i64>(0))
            .unwrap(),
        1
    );
}
