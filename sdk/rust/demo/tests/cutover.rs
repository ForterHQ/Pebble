use pebble_core::{service::Config, sync::Streams, PebbleClient, ReplicaDirectory};
use pebble_demo::{Demo, DemoCommand};
use serde_json::json;
use std::sync::Arc;

fn credentials(id: &str) -> Vec<u8> {
    serde_json::to_vec(&json!({
        "access_token": "test", "refresh_token": "test",
        "session_id": format!("s-{id}"), "key_id": "test",
        "signing_key": "MDEyMzQ1Njc4OTAxMjM0NTY3ODkwMTIzNDU2Nzg5MDE",
        "expires_at": 1, "record": { "id": id, "collectionId": "users", "name": id },
    }))
    .unwrap()
}

fn open(directory: &tempfile::TempDir) -> Arc<PebbleClient> {
    PebbleClient::from_parts(
        Config {
            endpoint: "https://example.test".into(),
            environment: "development".into(),
            user_agent: "Pebble Test".into(),
            accept_language: "en".into(),
            allow_insecure_http: false,
        },
        &[],
        ReplicaDirectory::Mobile(directory.path().into()),
        Streams::default(),
    )
    .unwrap()
}

#[tokio::test]
async fn switching_accounts_cancels_old_demo_and_preserves_offline_edits() {
    let directory = tempfile::tempdir().unwrap();
    let alice = credentials("alice");
    let client = open(&directory);
    client.service().restore_session(&alice).unwrap();
    let first = client.replica().await.unwrap();
    assert!(Arc::ptr_eq(&first, &client.replica().await.unwrap()));
    let demo = Demo::open(first.replica.clone()).await.unwrap();
    let observer = demo.observe().unwrap();
    assert!(observer.next().await.unwrap().unwrap().todos.is_empty());

    let tag = demo
        .execute(DemoCommand::SaveTag {
            id: None,
            name: " Work ".into(),
            color: "blue".into(),
        })
        .await
        .unwrap()
        .unwrap();
    let command = serde_json::from_value(json!({
        "kind": "saveTask", "title": " Offline ", "note": "", "groupId": "",
        "defaultReminder": true, "tagIds": [&tag, &tag],
        "schedule": { "kind": "none", "startsAt": "", "endsAt": "", "timeZone": "UTC", "reminder": "" },
    })).unwrap();
    let id = demo.execute(command).await.unwrap().unwrap();
    let snapshot = observer.next().await.unwrap().unwrap();
    assert_eq!(snapshot.todos[0].title, "Offline");
    assert_eq!(snapshot.todos[0].tag_ids, [tag.clone()]);

    // A tag deletion and all association updates are visible in the same publication.
    demo.execute(DemoCommand::DeleteTag { id: tag })
        .await
        .unwrap();
    let snapshot = observer.next().await.unwrap().unwrap();
    assert!(snapshot.tags.is_empty());
    assert!(snapshot.todos[0].tag_ids.is_empty());

    client
        .service()
        .restore_session(&credentials("bob"))
        .unwrap();
    assert!(observer.next().await.unwrap().is_none());
    assert!(demo
        .execute(DemoCommand::SetTaskStatus {
            id: id.clone(),
            status: "completed".into()
        })
        .await
        .is_err());
    let bob = Demo::open(client.replica().await.unwrap().replica.clone())
        .await
        .unwrap();
    assert!(bob
        .observe()
        .unwrap()
        .next()
        .await
        .unwrap()
        .unwrap()
        .todos
        .is_empty());
    client.close();
    assert!(client.service().restore_session(&alice).is_err());

    let reopened = open(&directory);
    reopened.service().restore_session(&alice).unwrap();
    let demo = Demo::open(reopened.replica().await.unwrap().replica.clone())
        .await
        .unwrap();
    let snapshot = demo.observe().unwrap().next().await.unwrap().unwrap();
    assert_eq!(snapshot.todos[0].id, id);
    assert!(snapshot.todos[0].tag_ids.is_empty());
}
