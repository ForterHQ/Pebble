import Foundation
internal import PebbleBindings

final class LocalDatabase: Sendable {
    private let native: LocalDatabaseHandle

    private init(native: LocalDatabaseHandle) {
        self.native = native
    }

    static func open(path: String, owner: String) async throws -> LocalDatabase {
        try await LocalDatabase(native: LocalDatabaseHandle.open(path: path, owner: owner))
    }

    static func open(service: PebbleService, generation: UInt64?, schema: Data) async throws -> LocalDatabase {
        try await LocalDatabase(native: service.openLocal(generation: generation, schema: schema))
    }

    func writeRows(_ steps: [DataStep]) async throws -> SqlWriteResult {
        try await cancellable { try await self.native.writeRows(steps: steps, cancel: $0) }
    }

    func close() {
        native.shutdown()
    }

    func query(_ statement: SqlStatement) async throws -> SqlRowSet {
        try await cancellable { try await self.native.query(statement: statement, cancel: $0) }
    }

    func readSnapshot(_ statements: [SqlStatement]) async throws -> [SqlRowSet] {
        try await cancellable { try await self.native.readSnapshot(statements: statements, cancel: $0) }
    }

    func writeTransaction(_ statements: [SqlStatement]) async throws -> SqlWriteResult {
        try await cancellable { try await self.native.writeTransaction(statements: statements, cancel: $0) }
    }

    func watchSnapshot(_ statements: [SqlStatement]) -> AsyncThrowingStream<[SqlRowSet], Error> {
        AsyncThrowingStream(bufferingPolicy: .bufferingNewest(1)) { continuation in
            let observer: SqlObservation
            do {
                observer = try native.watchSnapshot(statements: statements)
            } catch {
                continuation.finish(throwing: error)
                return
            }
            let task = Task {
                do {
                    while let rows = try await observer.next() {
                        continuation.yield(rows)
                    }
                    continuation.finish()
                } catch {
                    continuation.finish(throwing: error)
                }
            }
            continuation.onTermination = { _ in
                observer.cancel()
                task.cancel()
            }
        }
    }

    func watch(_ statement: SqlStatement) -> AsyncThrowingStream<SqlRowSet, Error> {
        AsyncThrowingStream(bufferingPolicy: .bufferingNewest(1)) { continuation in
            let task = Task {
                do {
                    for try await snapshot in self.watchSnapshot([statement]) {
                        continuation.yield(snapshot[0])
                    }
                    continuation.finish()
                } catch {
                    continuation.finish(throwing: error)
                }
            }
            continuation.onTermination = { _ in task.cancel() }
        }
    }

    private func cancellable<T>(_ operation: (SqlCancellation) async throws -> T) async throws -> T {
        let token = SqlCancellation()
        return try await withTaskCancellationHandler {
            try await operation(token)
        } onCancel: {
            token.cancel()
        }
    }
}
