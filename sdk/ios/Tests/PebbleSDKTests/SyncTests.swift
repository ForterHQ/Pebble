import GRDB
import XCTest
@testable import PebbleSDK

final class SyncTests: XCTestCase {
    func testSubscriptionEncodesSyncParameters() throws {
        let subscription = DatabaseSubscription(stream: "notes_by_tag", parameters: ["tag": .string("work")], priority: 1)
        let data = try JSONEncoder().encode(subscription)
        XCTAssertEqual(try JSONDecoder().decode(DatabaseSubscription.self, from: data), subscription)
        let json = try XCTUnwrap(JSONSerialization.jsonObject(with: data) as? [String: Any])
        XCTAssertEqual(json["stream"] as? String, "notes_by_tag")
        XCTAssertEqual(json["override_priority"] as? Int, 1)
        XCTAssertEqual((json["parameters"] as? [String: String])?["tag"], "work")
    }

    func testGRDBCommitsAndRollsBackLocalRowsAndCRUDTogether() async throws {
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: directory) }
        let url = URL(string: "https://example.test")!
        let client = try RealtimeSyncCoordinator(baseURL: url, databaseURL: directory.appendingPathComponent("notes.sqlite"),
                                                 principal: "users:alice", session: .shared, auth: AuthClient(baseURL: url))
        let schema: [String: JSONValue] = ["tables": .array(
            ["notes", "tags"].map { name in .object([
                "name": .string(name),
                "columns": .array([.object(["name": .string("title"), "type": .string("text")])]),
            ]) }
        )]
        try await client.replaceSchema(schema)
        let events = try await client.events()
        var changes = events.makeAsyncIterator()
        let tx = try await client.writeTransaction([
            DatabaseSQL("INSERT INTO notes(id,title) VALUES ('n1','old')"),
            DatabaseSQL("UPDATE notes SET title='new' WHERE id='n1'"),
        ])
        XCTAssertGreaterThan(tx, 0)
        var expectedChange = await changes.next()
        guard case .tablesChanged(let inserted)? = expectedChange else {
            return XCTFail("Expected committed managed table change")
        }
        XCTAssertEqual(inserted, ["notes"])
        let queue = DatabaseSQL("SELECT tx_id,kind,data FROM pebble_sync_crud ORDER BY id")
        let before = try await client.query(queue)
        XCTAssertEqual(before.map { $0["tx_id"] }, [.integer(tx), .integer(tx)])
        XCTAssertEqual(before.map { $0["kind"] }, [.string("PUT"), .string("PATCH")])
        XCTAssertEqual(before.last?["data"], .string(#"{"title":"new"}"#))
        do {
            _ = try await client.writeTransaction([
                DatabaseSQL("UPDATE notes SET title='rolled back' WHERE id='n1'"),
                DatabaseSQL("/* a ; comment */ COMMIT"),
            ])
            XCTFail("The SDK should reject SQL transaction control")
        } catch {
            let rows = try await client.query(DatabaseSQL("SELECT title FROM notes"))
            let after = try await client.query(queue)
            XCTAssertEqual(rows.first?["title"], .string("new"))
            XCTAssertEqual(after, before)
        }
        do {
            _ = try await client.writeTransaction([
                DatabaseSQL("UPDATE notes SET title='also rolled back' WHERE id='n1'"),
                DatabaseSQL("INSERT INTO notes(id,title) VALUES ('oversized',?)",
                            args: [.string(String(repeating: "x", count: 2 * 1024 * 1024))]),
            ])
            XCTFail("Expected the upload size limit to roll back both writes")
        } catch {
            let rows = try await client.query(DatabaseSQL("SELECT title FROM notes"))
            let after = try await client.query(queue)
            XCTAssertEqual(rows, [["title": .string("new")]])
            XCTAssertEqual(after, before)
        }
        _ = try await client.writeTransaction([DatabaseSQL("INSERT INTO tags(id,title) VALUES ('t1','tag')")])
        expectedChange = await changes.next()
        guard case .tablesChanged(let changed)? = expectedChange else {
            return XCTFail("Expected committed tag change")
        }
        XCTAssertEqual(changed, ["tags"])
        await client.stopAutomaticSync()
    }

    func testGRDBAndJSONPreserveInt64Values() throws {
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: directory) }
        let db = try GRDBSyncDatabase(url: directory.appendingPathComponent("integers.sqlite"))
        let big = JSONValue.integer(9007199254740993)
        let max = JSONValue.integer(Int64.max)
        let expected = ["big": big, "max": max]
        let literals = try db.query(DatabaseSQL("SELECT 9007199254740993 AS big, 9223372036854775807 AS max")).rows
        XCTAssertEqual(literals, [expected])
        let bound = try db.query(DatabaseSQL("SELECT ? AS big, ? AS max", args: [big, max])).rows
        XCTAssertEqual(bound, [expected])
        let json = try JSONEncoder().encode(expected)
        XCTAssertEqual(try JSONDecoder().decode([String: JSONValue].self, from: json), expected)
    }

    func testOfflineWriteSurvivesReopenAndIsAccountScoped() async throws {
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: directory) }
        let path = directory.appendingPathComponent("notes.sqlite")
        let url = URL(string: "https://example.test")!
        let auth = AuthClient(baseURL: url)
        let id: String
        do {
            let client = try RealtimeSyncCoordinator(baseURL: url, databaseURL: path,
                                                     principal: "users:alice", session: .shared, auth: auth)
            let result = try await client.perform(DatabaseMutation(collection: "notes", operation: "create",
                                                                  data: ["title": .string("airplane mode")]))
            id = result.id
            let rows = try await client.rows(in: "notes")
            XCTAssertEqual(rows.first?["title"], .string("airplane mode"))
            await client.stopAutomaticSync()
        }
        let reopened = try RealtimeSyncCoordinator(baseURL: url, databaseURL: path,
                                                   principal: "users:alice", session: .shared, auth: auth)
        let rows = try await reopened.rows(in: "notes")
        XCTAssertEqual(rows.first?["id"], .string(id))
        XCTAssertThrowsError(try RealtimeSyncCoordinator(baseURL: url, databaseURL: path,
                                                         principal: "users:bob", session: .shared, auth: auth))
    }

    func testUnavailableSyncServiceDoesNotReportLocalOperationsFailed() async throws {
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: directory) }
        let url = URL(string: "http://127.0.0.1:1")!
        let auth = AuthClient(baseURL: url)
        let credentials = fixtureCredentials()
        try await auth.restore(credentials)
        let coordinator = try RealtimeSyncCoordinator(baseURL: url, databaseURL: directory.appendingPathComponent("offline.sqlite"),
                                                      principal: credentials.user.principal, session: .shared, auth: auth)
        try await coordinator.replaceSchema(["tables": .array([.object([
            "name": .string("notes"),
            "columns": .array([.object(["name": .string("title"), "type": .string("text")])]),
        ])])])
        let events = try await coordinator.events()
        let statuses = try await coordinator.syncStatuses()
        let retrying = expectation(description: "Connection failure becomes a retry state")
        let downloadError = expectation(description: "Download failure is published in the sync status")
        let changed = expectation(description: "Local write publishes a table change")
        let observer = Task {
            for await event in events {
                switch event {
                case .connectionRetrying(true): retrying.fulfill()
                case .tablesChanged(let tables) where tables == ["notes"]: changed.fulfill()
                case .failed(let message): XCTFail("Offline network failure reached database operations: \(message)")
                default: break
                }
            }
        }
        let statusObserver = Task {
            for await status in statuses where status.downloadError?.retryable == true {
                XCTAssertTrue(status.retrying)
                downloadError.fulfill()
                break
            }
        }
        defer { observer.cancel(); statusObserver.cancel() }

        try await coordinator.setSyncEnabled(true)
        try await coordinator.syncInBackground()
        await fulfillment(of: [retrying, downloadError], timeout: 5)
        let transaction = try await coordinator.writeTransaction([
            DatabaseSQL("INSERT INTO notes(id,title) VALUES ('n1','offline')"),
        ])
        XCTAssertGreaterThan(transaction, 0)
        await fulfillment(of: [changed], timeout: 2)
        let rows = try await coordinator.query(DatabaseSQL("SELECT title FROM notes"))
        XCTAssertEqual(rows, [["title": .string("offline")]])
        await coordinator.stopAutomaticSync()
    }

    func testSyncSettingIsSharedAndLocalWritesContinueWhilePaused() async throws {
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: directory) }
        let url = URL(string: "http://127.0.0.1:1")!
        let auth = AuthClient(baseURL: url)
        let credentials = fixtureCredentials()
        try await auth.restore(credentials)
        let path = directory.appendingPathComponent("notes.sqlite")
        let coordinator = try RealtimeSyncCoordinator(baseURL: url, databaseURL: path,
                                                      principal: credentials.user.principal, session: .shared, auth: auth)
        let shared = try RealtimeSyncCoordinator(baseURL: url, databaseURL: path,
                                                 principal: credentials.user.principal, session: .shared, auth: auth,
                                                 syncOnWrite: false)
        try await coordinator.replaceSchema(["tables": .array([.object([
            "name": .string("notes"),
            "columns": .array([.object(["name": .string("title"), "type": .string("text")])]),
        ])])])
        let statuses = try await shared.syncStatuses()
        let watched = try await shared.watch(DatabaseSQL("SELECT title FROM notes"))
        let enabled = try await coordinator.syncEnabled()
        XCTAssertFalse(enabled)
        do {
            try await coordinator.syncInBackground()
            XCTFail("A paused client started manual sync")
        } catch PebbleError.syncPaused {}
        do {
            _ = try await coordinator.requestCheckpoint()
            XCTFail("A paused client requested a checkpoint")
        } catch PebbleError.syncPaused {}

        let enabledInSharedClient = expectation(description: "The shared observer sees sync enabled")
        let queuedWhilePaused = expectation(description: "Status reports queued writes while paused")
        let rowsWhilePaused = expectation(description: "The shared watch reads the paused client's write")
        let statusObserver = Task {
            var reportedEnabled = false
            for await status in statuses {
                if status.syncEnabled && !reportedEnabled {
                    reportedEnabled = true
                    enabledInSharedClient.fulfill()
                }
                if !status.syncEnabled && status.queuedTransactions == 1 {
                    XCTAssertFalse(status.connected)
                    XCTAssertFalse(status.retrying)
                    queuedWhilePaused.fulfill()
                    break
                }
            }
        }
        let rowsObserver = Task {
            for try await rows in watched where rows == [["title": .string("offline")]] {
                rowsWhilePaused.fulfill()
                break
            }
        }
        defer {
            statusObserver.cancel()
            rowsObserver.cancel()
        }
        try await coordinator.setSyncEnabled(true)
        await fulfillment(of: [enabledInSharedClient], timeout: 5)
        let reopened = try RealtimeSyncCoordinator(baseURL: url, databaseURL: path,
                                                   principal: credentials.user.principal, session: .shared, auth: auth)
        let persisted = try await reopened.syncEnabled()
        XCTAssertTrue(persisted)
        let other = try RealtimeSyncCoordinator(baseURL: url, databaseURL: directory.appendingPathComponent("other.sqlite"),
                                                principal: "users:other", session: .shared, auth: auth)
        let otherEnabled = try await other.syncEnabled()
        XCTAssertFalse(otherEnabled)

        try await coordinator.setSyncEnabled(false)
        _ = try await coordinator.writeTransaction([DatabaseSQL("INSERT INTO notes(id,title) VALUES ('n1','offline')")])
        await fulfillment(of: [queuedWhilePaused, rowsWhilePaused], timeout: 5)
        let paused = try await reopened.syncEnabled()
        XCTAssertFalse(paused)
    }

    func testWatchFollowsManagedViewAndRawJoinAcrossDatabaseInstances() async throws {
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: directory) }
        let server = URL(string: "https://example.test")!
        let path = directory.appendingPathComponent("shared.sqlite")
        let auth = AuthClient(baseURL: server)
        let reader = try RealtimeSyncCoordinator(baseURL: server, databaseURL: path,
                                                 principal: "users:alice", session: .shared, auth: auth)
        let writer = try RealtimeSyncCoordinator(baseURL: server, databaseURL: path,
                                                 principal: "users:alice", session: .shared, auth: auth)
        try await reader.replaceSchema(["tables": .array([.object([
            "name": .string("notes"), "view_name": .string("note_view"), "local_only": .bool(true),
            "columns": .array([.object(["name": .string("title"), "type": .string("text")])]),
        ])])])
        _ = try await reader.writeTransaction([
            DatabaseSQL("CREATE TABLE labels (id TEXT PRIMARY KEY, label TEXT) WITHOUT ROWID"),
            DatabaseSQL("CREATE TABLE unrelated (id TEXT PRIMARY KEY)"),
            DatabaseSQL("INSERT INTO note_view(id,title) VALUES ('1','first')"),
            DatabaseSQL("INSERT INTO labels VALUES ('1','old')"),
        ])
        let snapshots = try await reader.watch(DatabaseSQL("""
            SELECT n.title,l.label FROM note_view n JOIN labels l ON l.id=n.id WHERE n.id=?
            """, args: [.string("1")]))
        let initial = expectation(description: "Initial snapshot")
        let raw = expectation(description: "Raw table change from the second SDK instance")
        let managed = expectation(description: "Managed view change from the second SDK instance")
        let duplicate = expectation(description: "No refresh from unrelated, unchanged, rolled back or idle data")
        duplicate.isInverted = true
        let observer = Task {
            do {
                var emission = 0
                for try await rows in snapshots {
                    emission += 1
                    switch emission {
                    case 1:
                        XCTAssertEqual(rows, [["title": .string("first"), "label": .string("old")]])
                        initial.fulfill()
                    case 2:
                        XCTAssertEqual(rows, [["title": .string("first"), "label": .string("new")]])
                        raw.fulfill()
                    case 3:
                        XCTAssertEqual(rows, [["title": .string("edited"), "label": .string("new")]])
                        managed.fulfill()
                    default: duplicate.fulfill()
                    }
                }
            } catch { XCTFail("Watch failed: \(error)") }
        }
        defer { observer.cancel() }
        await fulfillment(of: [initial], timeout: 1)
        _ = try await writer.writeTransaction([DatabaseSQL("UPDATE labels SET label='new' WHERE id='1'")])
        await fulfillment(of: [raw], timeout: 2)
        _ = try await writer.writeTransaction([DatabaseSQL("UPDATE note_view SET title='edited' WHERE id='1'")])
        await fulfillment(of: [managed], timeout: 2)
        _ = try await writer.writeTransaction([
            DatabaseSQL("UPDATE note_view SET title=title WHERE id='1'"),
            DatabaseSQL("INSERT INTO labels VALUES ('outside query','new')"),
            DatabaseSQL("INSERT INTO unrelated VALUES ('1')"),
        ])
        do {
            _ = try await writer.writeTransaction([
                DatabaseSQL("UPDATE labels SET label='rolled back' WHERE id='1'"),
                DatabaseSQL("INSERT INTO unrelated VALUES ('1')"),
            ])
            XCTFail("Expected the transaction to roll back")
        } catch { }
        await fulfillment(of: [duplicate], timeout: 0.2)
    }

    func testNativeReaderObservesLocalAndSharedCommits() async throws {
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: directory) }
        let url = URL(string: "https://example.test")!
        let credentials = fixtureCredentials()
        let auth = AuthClient(baseURL: url)
        try await auth.restore(credentials)
        let database = DatabaseClient(baseURL: url, session: .shared, auth: auth, syncParameters: [:],
                                      includeDefaultStreams: true, databaseDirectory: directory, syncOnWrite: false)
        try await database.replaceSchema(["tables": .array([.object([
            "name": .string("notes"), "view_name": .string("note_view"),
            "columns": .array([.object(["name": .string("title"), "type": .string("text")])]),
        ])])])
        try await database.writeTransaction([
            DatabaseSQL("CREATE TABLE labels (id TEXT PRIMARY KEY, label TEXT) WITHOUT ROWID"),
            DatabaseSQL("CREATE TABLE unrelated (id TEXT PRIMARY KEY)"),
            DatabaseSQL("INSERT INTO labels VALUES ('1','old')"),
        ])
        let reader = try await database.reader()
        XCTAssertFalse(reader is any DatabaseWriter)
        let writer = try RealtimeSyncCoordinator(baseURL: url, databaseURL: URL(fileURLWithPath: reader.path),
                                                 principal: credentials.user.principal, session: .shared, auth: auth,
                                                 syncOnWrite: false)
        let initial = expectation(description: "Initial empty query")
        let local = expectation(description: "Offline local write observed")
        let shared = expectation(description: "Commit from another SQLite connection observed")
        let duplicate = expectation(description: "No duplicate result")
        duplicate.isInverted = true
        let observation = ValueObservation.tracking { db in
            try String.fetchAll(db, sql: """
                SELECT n.title || ':' || l.label FROM note_view n JOIN labels l ON l.id=n.id WHERE n.id='1'
                """)
        }
        let observer = Task {
            var count = 0
            for try await rows in observation.values(in: reader) {
                count += 1
                switch count {
                case 1: XCTAssertEqual(rows, []); initial.fulfill()
                case 2: XCTAssertEqual(rows, ["offline:old"]); local.fulfill()
                case 3: XCTAssertEqual(rows, ["offline:new"]); shared.fulfill()
                default: duplicate.fulfill()
                }
            }
        }
        defer { observer.cancel() }
        await fulfillment(of: [initial], timeout: 2)
        let tx = try await database.writeTransaction([
            DatabaseSQL("INSERT INTO note_view(id,title) VALUES ('1','offline')"),
        ])
        XCTAssertGreaterThan(tx, 0)
        await fulfillment(of: [local], timeout: 2)
        await database.stopAutomaticSync()
        _ = try await writer.writeTransaction([DatabaseSQL("UPDATE labels SET label='new' WHERE id='1'")])
        await fulfillment(of: [shared], timeout: 2)
        _ = try await writer.writeTransaction([
            DatabaseSQL("INSERT INTO unrelated VALUES ('1')"),
            DatabaseSQL("UPDATE note_view SET title=title WHERE id='1'"),
        ])
        try await auth.clearLocalSession()
        try await assertReaderClosed(reader)
        _ = try await writer.writeTransaction([DatabaseSQL("UPDATE labels SET label='after sign-out' WHERE id='1'")])
        await fulfillment(of: [duplicate], timeout: 0.2)

        try await auth.restore(credentials)
        let reopened = try await database.reader()
        let titles = try await reopened.read { try String.fetchAll($0, sql: "SELECT title FROM note_view") }
        XCTAssertEqual(titles, ["offline"])
        XCTAssertEqual(reopened.path, reader.path)

        var other = credentials
        other.user = UserPayload(id: "bob", collectionId: credentials.user.collectionId, name: "",
                                 accountType: "registered", status: "active", extra: [:])
        try await auth.restore(other)
        try await assertReaderClosed(reopened)
        let otherReader = try await database.reader()
        XCTAssertNotEqual(otherReader.path, reader.path)
        let otherNotes = try await otherReader.read { try Int.fetchOne($0, sql: "SELECT COUNT(*) FROM pebble_sync_rows") }
        XCTAssertEqual(otherNotes, 0)
    }

    private func assertReaderClosed(_ reader: any DatabaseReader) async throws {
        let deadline = ContinuousClock.now + .seconds(2)
        while ContinuousClock.now < deadline {
            if (try? await reader.read({ try Int.fetchOne($0, sql: "SELECT 1") })) == nil { return }
            try await Task.sleep(for: .milliseconds(10))
        }
        XCTFail("The old reader could still read after its account changed")
    }
}

extension SyncTests {
    func testRealServerUploadsOfflineWriteAfterSigningInAgain() async throws {
        let env = ProcessInfo.processInfo.environment
        guard let base = env["SYNC_E2E_URL"], let raw = env["SYNC_E2E_CREDENTIALS"],
              let password = env["SYNC_E2E_PASSWORD"] else { throw XCTSkip("Run scripts/e2e.py") }
        let url = try XCTUnwrap(URL(string: base))
        let credentials = try JSONDecoder().decode(AuthSession.self, from: Data(raw.utf8))
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: directory) }
        let suite = UUID().uuidString
        defer { UserDefaults(suiteName: suite)?.removePersistentDomain(forName: suite) }
        let store = SessionStore(endpoint: url, directory: directory, defaultsSuite: suite)
        try store.save(AuthSession(accessToken: credentials.accessToken, refreshToken: credentials.refreshToken,
                                   sessionID: credentials.sessionID, keyID: credentials.keyID,
                                   signingKey: credentials.signingKey, expiresAt: 1, user: credentials.user))
        let config = URLSessionConfiguration.ephemeral
        config.protocolClasses = [StubProtocol.self]
        let offline = URLSession(configuration: config)
        let logoutAttempt = expectation(description: "Remote logout attempted while offline")
        StubProtocol.handler = { request in
            if request.url?.lastPathComponent == "logout" { logoutAttempt.fulfill() }
            throw URLError(.notConnectedToInternet)
        }
        let auth = AuthClient(baseURL: url, session: offline, storage: store)
        let database = DatabaseClient(baseURL: url, session: offline, auth: auth, syncParameters: [:],
                                      includeDefaultStreams: true, databaseDirectory: directory, syncOnWrite: false)
        try await auth.restoreSession()
        try await database.replaceSchema(["tables": .array([.object([
            "name": .string("notes"),
            "columns": .array([.object(["name": .string("title"), "type": .string("text")])]),
        ])])])
        let reader = try await database.reader()
        let write = try await database.execute(DatabaseMutation(collection: "notes", operation: "create",
                                                                 data: ["title": .string("queued before logout")]))
        let query = DatabaseSQL("SELECT title FROM notes WHERE id=?", args: [.string(write.id)])
        let rows = try await database.query(query)
        XCTAssertEqual(rows.first?["title"], .string("queued before logout"))
        try await auth.logout()
        XCTAssertNil(try store.load())
        try await assertReaderClosed(reader)
        await fulfillment(of: [logoutAttempt], timeout: 5)

        let online = Pebble(url: url, persistSession: false, databaseDirectory: directory)
        let login = try await online.auth.login(target: "swift@example.test", password: password)
        XCTAssertEqual(login.user.principal, credentials.user.principal)
        let reopened = try await online.database.query(query)
        XCTAssertEqual(reopened, rows)
        let initiallyEnabled = try await online.syncEnabled()
        XCTAssertFalse(initiallyEnabled)

        let second = try RealtimeSyncCoordinator(baseURL: url, databaseURL: directory.appendingPathComponent("second.sqlite"),
                                                 principal: login.user.principal, session: .shared, auth: online.auth)
        _ = try await second.subscribe(DatabaseSubscription(stream: "notes"))
        try await second.setSyncEnabled(true)
        _ = try await second.synchronize()
        let beforeEnabling = try await second.rows(in: "notes")
        XCTAssertFalse(beforeEnabling.contains { $0["id"] == .string(write.id) })

        try await online.setSyncEnabled(true)
        try await online.database.synchronize()
        _ = try await second.synchronize()
        let downloaded = try await second.rows(in: "notes")
        XCTAssertTrue(downloaded.contains { $0["id"] == .string(write.id) && $0["title"] == .string("queued before logout") })
        await second.stopAutomaticSync()
        await online.realtime.stop()
    }

    func testRealServerBidirectionalSync() async throws {
        let env = ProcessInfo.processInfo.environment
        guard let base = env["SYNC_E2E_URL"], let credentials = env["SYNC_E2E_CREDENTIALS"],
              let admin = env["SYNC_E2E_ADMIN"] else {
            throw XCTSkip("Run scripts/e2e.py")
        }
        let url = try XCTUnwrap(URL(string: base))
        let auth = AuthClient(baseURL: url)
        let session = try JSONDecoder().decode(AuthSession.self, from: Data(credentials.utf8))
        try await auth.restore(session)
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: directory) }
        let bPath = directory.appendingPathComponent("b.sqlite")
        let a = try RealtimeSyncCoordinator(baseURL: url, databaseURL: directory.appendingPathComponent("a.sqlite"),
                                            principal: session.user.principal, session: .shared, auth: auth)
        let b = try RealtimeSyncCoordinator(baseURL: url, databaseURL: bPath,
                                            principal: session.user.principal, session: .shared, auth: auth,
                                            includeDefaultStreams: false)
        let noteColumns: JSONValue = .array(
            ["title", "tags", "labels", "location", "related", "attachments", "done"].map {
                .object(["name": .string($0), "type": .string($0 == "done" ? "integer" : "text")])
            }
        )
        try await a.replaceSchema(["tables": .array([.object(["name": .string("notes"), "columns": noteColumns])])])
        try await b.replaceSchema(["tables": .array([.object(["name": .string("notes"), "columns": noteColumns,
                                                              "direct": .bool(true)])])])
        _ = try await a.subscribe(DatabaseSubscription(stream: "notes"))
        let bSubscription = try await b.subscribe(DatabaseSubscription(stream: "notes"))
        let write = try await a.perform(DatabaseMutation(collection: "notes", operation: "create", data: [
            "title": .string("from Apple"),
            "done": .bool(true),
            "tags": .array([.string("123"), .integer(123), .null]),
            "labels": .array([.string("work"), .string("home")]),
            "location": .object(["lon": .number(20.5), "lat": .integer(10)]),
        ]))
        let localRows = try await a.rows(in: "notes")
        XCTAssertTrue(localRows.contains { $0["id"] == .string(write.id) })
        try await a.setSyncEnabled(true)
        try await b.setSyncEnabled(true)
        _ = try await a.synchronize()
        _ = try await b.synchronize()
        let streams = try await b.syncStreams()
        let notes = try XCTUnwrap(streams.first { $0.name == "notes" })
        XCTAssertTrue(notes.active)
        XCTAssertTrue(notes.hasExplicitSubscription)
        XCTAssertNotNil(notes.lastSyncedAt)
        let remoteRows = try await b.rows(in: "notes")
        XCTAssertTrue(remoteRows.contains { $0["id"] == .string(write.id) && $0["title"] == .string("from Apple") })
        let physicalRows = try await b.query(DatabaseSQL("SELECT title FROM notes WHERE id=?", args: [.string(write.id)]))
        XCTAssertEqual(physicalRows.first?["title"], .string("from Apple"))
        let remoteNote = try XCTUnwrap(remoteRows.first { $0["id"] == .string(write.id) })
        XCTAssertEqual(remoteNote["tags"], .string(#"["123",123,null]"#))
        XCTAssertEqual(remoteNote["labels"], .string(#"["work","home"]"#))
        XCTAssertEqual(remoteNote["related"], .string("[]"))
        XCTAssertEqual(remoteNote["attachments"], .string("[]"))
        XCTAssertEqual(remoteNote["done"], .integer(1))
        let typesQuery = DatabaseSQL("""
            SELECT typeof(tags) AS storage, json_type(tags) AS kind, json_extract(location,'$.lon') AS lon
            FROM notes WHERE id=?
            """, args: [.string(write.id)])
        let types = try await b.query(typesQuery)
        XCTAssertEqual(types.first, ["storage": .string("text"), "kind": .string("array"), "lon": .number(20.5)])

        try await a.setSyncEnabled(false)
        let recordURL = url.appendingPathComponent("api/collections/notes/records").appendingPathComponent(write.id)
        let editorURL = recordURL.appending(queryItems: [URLQueryItem(name: "jsonDocuments", value: "1")])
        var edit = URLRequest(url: editorURL)
        edit.httpMethod = "PATCH"
        edit.setValue(admin, forHTTPHeaderField: "Authorization")
        edit.setValue("multipart/form-data; boundary=PebbleRecord", forHTTPHeaderField: "Content-Type")
        edit.setValue("development", forHTTPHeaderField: "X-Sync-Environment")
        let multipart = """
            --PebbleRecord
            Content-Disposition: form-data; name="@jsonPayload"

            {"title":"from Turso","related":["\(write.id)"]}
            --PebbleRecord
            Content-Disposition: form-data; name="@jsonPayload"

            {"tags":123456789012345678901}
            --PebbleRecord
            Content-Disposition: form-data; name="attachments"; filename="sample.txt"
            Content-Type: text/plain

            sample content
            --PebbleRecord--

            """
        edit.httpBody = Data(multipart.replacingOccurrences(of: "\n", with: "\r\n").utf8)
        let (editBody, editResponse) = try await URLSession.shared.data(for: edit)
        XCTAssertEqual((editResponse as? HTTPURLResponse)?.statusCode, 200, String(decoding: editBody, as: UTF8.self))
        let edited = try JSONDecoder().decode([String: JSONValue].self, from: editBody)
        let expectedDocuments: JSONValue = .object(["tags": .string("123456789012345678901")])
        XCTAssertEqual(edited["@jsonDocuments"], expectedDocuments)
        var reopenEditor = URLRequest(url: editorURL)
        reopenEditor.setValue(admin, forHTTPHeaderField: "Authorization")
        reopenEditor.setValue("development", forHTTPHeaderField: "X-Sync-Environment")
        let (reopenedBody, reopenedResponse) = try await URLSession.shared.data(for: reopenEditor)
        XCTAssertEqual((reopenedResponse as? HTTPURLResponse)?.statusCode, 200)
        let reloaded = try JSONDecoder().decode([String: JSONValue].self, from: reopenedBody)
        XCTAssertEqual(reloaded["@jsonDocuments"], expectedDocuments)
        guard case .array(let attachments) = edited["attachments"] else {
            return XCTFail("Expected uploaded attachment references")
        }
        XCTAssertEqual(attachments.count, 1)
        let pausedRows = try await a.rows(in: "notes")
        XCTAssertEqual(pausedRows.first { $0["id"] == .string(write.id) }?["title"], .string("from Apple"))
        try await a.setSyncEnabled(true)
        _ = try await a.synchronize()
        let sourceCheckpoint = try await a.requestCheckpoint()
        try await sourceCheckpoint.waitForSync(timeout: .seconds(5))
        let query = DatabaseSQL("SELECT title,tags,labels,related,attachments FROM notes WHERE id=?", args: [.string(write.id)])
        let downloaded = try await a.query(query)
        XCTAssertEqual(downloaded.first?["title"], .string("from Turso"))
        XCTAssertEqual(downloaded.first?["tags"], .string("123456789012345678901"))
        XCTAssertEqual(downloaded.first?["related"], try .sqliteJSON(.array([.string(write.id)])))
        XCTAssertEqual(downloaded.first?["attachments"], try .sqliteJSON(.array(attachments)))

        let watched = try await a.watch(query)
        let nativeReader = try await a.reader()
        let nativeInitial = expectation(description: "GRDB ValueObservation reads the initial local snapshot")
        let nativeUpdate = expectation(description: "The downloaded SQLite commit reaches GRDB ValueObservation")
        let nativeObserver = Task {
            let titles = ValueObservation.tracking { db in
                try String.fetchOne(db, sql: "SELECT title FROM notes WHERE id=?", arguments: [write.id])
            }.removeDuplicates()
            for try await title in titles.values(in: nativeReader) {
                if title == "from Turso" { nativeInitial.fulfill() }
                if title == "from direct SQLite" {
                    nativeUpdate.fulfill()
                    break
                }
            }
        }
        defer { nativeObserver.cancel() }
        let remoteUpdate = expectation(description: "The downloaded SQLite commit refreshes the query")
        let observer = Task {
            for try await rows in watched where rows.first?["title"] == .string("from direct SQLite") {
                XCTAssertEqual(rows.first?["tags"], .string(#""123""#))
                XCTAssertEqual(rows.first?["labels"], .string("[]"))
                remoteUpdate.fulfill()
                break
            }
        }
        defer { observer.cancel() }
        await fulfillment(of: [nativeInitial], timeout: 5)
        let refreshed = try await auth.refresh()
        XCTAssertNotEqual(refreshed.accessToken, session.accessToken)
        let sharedWriter = try RealtimeSyncCoordinator(baseURL: url, databaseURL: bPath, principal: session.user.principal,
                                                       session: .shared, auth: auth, syncOnWrite: false)
        let update = try await sharedWriter.writeTransaction([DatabaseSQL("UPDATE notes SET title=?,tags=?,labels='[]' WHERE id=?",
            args: [.string("from direct SQLite"), try .sqliteJSON(.string("123")), .string(write.id)])])
        XCTAssertGreaterThan(update, 0)
        let checkpoint = try await b.requestCheckpoint()
        try await checkpoint.waitForSync(timeout: .seconds(5))
        let hasSynced = try await checkpoint.hasSynced
        XCTAssertTrue(hasSynced)
        await fulfillment(of: [remoteUpdate, nativeUpdate], timeout: 5)

        _ = try await b.perform(DatabaseMutation(collection: "notes", operation: "update", id: write.id,
                                                  data: ["tags": try .sqliteJSON(.null), "related": .array([]),
                                                         "attachments": .array([])]))
        _ = try await b.synchronize()
        let jsonNull = try await b.query(typesQuery)
        XCTAssertEqual(jsonNull.first?["storage"], .string("text"))
        XCTAssertEqual(jsonNull.first?["kind"], .string("null"))
        let clearedValues = try await b.query(query)
        XCTAssertEqual(clearedValues.first?["related"], .string("[]"))
        XCTAssertEqual(clearedValues.first?["attachments"], .string("[]"))
        _ = try await b.perform(DatabaseMutation(collection: "notes", operation: "update", id: write.id,
                                                  data: ["tags": .null]))
        _ = try await b.synchronize()
        let sqlNull = try await b.query(typesQuery)
        XCTAssertEqual(sqlNull.first?["storage"], .string("null"))
        XCTAssertEqual(sqlNull.first?["kind"], .null)

        let scopedRows = try await bSubscription.rows(in: "notes")
        XCTAssertTrue(scopedRows.contains { $0["id"] == .string(write.id) })
        try await b.clearCache(clearLocal: false, soft: true, discardPending: false)
        do {
            _ = try await checkpoint.hasSynced
            XCTFail("A clear must invalidate existing checkpoint requests")
        } catch PebbleError.database {
            // The request belonged to the cleared cache.
        }
        let clearedRows = try await bSubscription.rows(in: "notes")
        let clearedState = await bSubscription.state
        XCTAssertTrue(clearedRows.isEmpty)
        XCTAssertEqual(clearedState, .connecting)
        _ = try await b.synchronize()
        let disconnectedRows = try await b.rows(in: "notes")
        XCTAssertTrue(disconnectedRows.isEmpty)
        let replacement = try await b.subscribe(DatabaseSubscription(stream: "notes"))
        _ = try await b.synchronize()
        let restoredRows = try await bSubscription.rows(in: "notes")
        XCTAssertTrue(restoredRows.contains { $0["id"] == .string(write.id) })
        await replacement.unsubscribe()
        await bSubscription.unsubscribe()
        await b.stopAutomaticSync()
        let reopened = try RealtimeSyncCoordinator(baseURL: url, databaseURL: bPath,
                                                  principal: session.user.principal, session: .shared, auth: auth)
        _ = try await reopened.synchronize()
        let retained = try await reopened.rows(in: "notes")
        XCTAssertTrue(retained.contains { $0["id"] == .string(write.id) })
        await a.stopAutomaticSync()
        _ = try await reopened.perform(DatabaseMutation(collection: "notes", operation: "delete", id: write.id))
        let survivor = try await reopened.perform(DatabaseMutation(collection: "notes", operation: "create",
                                                                   data: ["title": .string("after compaction")]))
        _ = try await reopened.synchronize()
        var compact = URLRequest(url: url.appendingPathComponent("api/admin/v1/compact"))
        compact.httpMethod = "POST"
        compact.setValue("application/json", forHTTPHeaderField: "Content-Type")
        compact.setValue("development", forHTTPHeaderField: "X-Sync-Environment")
        compact.httpBody = Data("{}".utf8)
        let (_, denied) = try await URLSession.shared.data(for: compact)
        XCTAssertEqual((denied as? HTTPURLResponse)?.statusCode, 403)
        compact.setValue(admin, forHTTPHeaderField: "Authorization")
        let (result, response) = try await URLSession.shared.data(for: compact)
        XCTAssertEqual((response as? HTTPURLResponse)?.statusCode, 200, String(decoding: result, as: UTF8.self))
        _ = try await a.synchronize()
        let afterDelete = try await a.rows(in: "notes")
        XCTAssertFalse(afterDelete.contains { $0["id"] == .string(write.id) })
        XCTAssertTrue(afterDelete.contains { $0["id"] == .string(survivor.id) && $0["title"] == .string("after compaction") })
        await a.stopAutomaticSync()
        await reopened.stopAutomaticSync()
    }
}
