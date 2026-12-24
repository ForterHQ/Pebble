package com.pebble.demo

import androidx.test.ext.junit.runners.AndroidJUnit4
import androidx.test.platform.app.InstrumentationRegistry
import com.pebble.sdk.AuthSession
import com.pebble.sdk.DatabaseSQL
import com.pebble.sdk.ReplicaColumn
import com.pebble.sdk.ReplicaMutation
import com.pebble.sdk.ReplicaSchema
import com.pebble.sdk.ReplicaTable
import com.pebble.sdk.rust.SqlValue
import com.pebble.sdk.Pebble
import com.pebble.sdk.UserFetchPolicy
import com.pebble.sdk.UserPayload
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import kotlinx.serialization.json.JsonPrimitive
import org.junit.Assert.*
import org.junit.Assume.assumeTrue
import org.junit.Test
import org.junit.runner.RunWith
import java.io.File
import java.util.UUID

@RunWith(AndroidJUnit4::class)
class PebbleSyncTest {
    private val context get() = InstrumentationRegistry.getInstrumentation().targetContext
    private val schema = ReplicaSchema(listOf(ReplicaTable("notes", listOf(ReplicaColumn("title", ReplicaColumn.ColumnType.Text)))))
    private val query = DatabaseSQL("SELECT title FROM notes ORDER BY id")

    private fun fixture(id: String) = AuthSession(
        "token", "refresh", "session", "key", "MDEyMzQ1Njc4OTAxMjM0NTY3ODkwMTIzNDU2Nzg5MDE", 1,
        UserPayload(id, "users", "Test", null, "registered", "active", emptyMap()),
    )

    @Test fun localSnapshotsTransactionsAndOfflineRestore() = runBlocking {
        val path = File(context.cacheDir, UUID.randomUUID().toString())
        suspend fun open(id: String): Pebble = Pebble(context, "https://example.test",
            persistSession = false, databaseDirectory = path).also { it.auth.restore(fixture(id)) }
        val first = open("alice")
        try {
            first.database.configureSchema(schema)
            val local = first.database.mutate(ReplicaMutation(ReplicaMutation.Action.PUT, "notes",
                values = mapOf("title" to JsonPrimitive("Draft"))))
            first.database.writeSqlTransaction(listOf(
                DatabaseSQL("UPDATE notes SET title=? WHERE id=?", listOf(SqlValue.Text("Saved"), SqlValue.Text(local))),
                DatabaseSQL("INSERT INTO notes VALUES('tmp','discard')"),
                DatabaseSQL("DELETE FROM notes WHERE id='tmp'"),
            ))
            val observed = withTimeout(5_000) { first.database.watchSnapshot(listOf(query)).first() }
            assertEquals(SqlValue.Text("Saved"), observed.single().rows.single().single())
            assertFalse(first.sync.enabled())
        } finally { first.close() }

        val reopened = open("alice")
        val other = open("bob")
        try {
            assertEquals(SqlValue.Text("Saved"), reopened.database.query(query).rows.single().single())
            other.database.configureSchema(schema)
            assertTrue(other.database.query(query).rows.isEmpty())
        } finally {
            reopened.close()
            other.close()
            path.deleteRecursively()
        }
    }

    @Test fun realServerRustSyncAndProfiles() = runBlocking {
        val options = InstrumentationRegistry.getArguments()
        val endpoint = options.getString("serverURL")
        val password = options.getString("password")
        assumeTrue(endpoint != null && password != null)
        val path = File(context.cacheDir, UUID.randomUUID().toString())
        val first = Pebble(context, endpoint!!, persistSession = false, databaseDirectory = File(path, "a"))
        val second = Pebble(context, endpoint, persistSession = false, databaseDirectory = File(path, "b"))
        try {
            val session = first.auth.login("swift@example.test", password!!)
            second.auth.restore(session)
            first.database.configureSchema(schema)
            second.database.configureSchema(schema)
            val edit = first.database.mutate(ReplicaMutation(ReplicaMutation.Action.PUT, "notes",
                values = mapOf("title" to JsonPrimitive("Android offline write"))))
            val target = DatabaseSQL("SELECT title FROM notes WHERE id=?", listOf(SqlValue.Text(edit)))
            first.sync.setEnabled(true)
            second.sync.setEnabled(true)
            first.setForeground(true)
            second.setForeground(true)
            first.sync.synchronize()
            val observed = withTimeout(10_000) {
                second.database.watchSnapshot(listOf(target)).first { it.single().rows.isNotEmpty() }
            }
            assertEquals(SqlValue.Text("Android offline write"), observed.single().rows.single().single())
            val profile = first.users.get(session.user.id, UserFetchPolicy.RemoteAndStore)
            assertNotNull(profile)
            assertEquals(profile, first.users.get(session.user.id, UserFetchPolicy.LocalOnly))
        } finally {
            first.close()
            second.close()
            path.deleteRecursively()
        }
    }
}
