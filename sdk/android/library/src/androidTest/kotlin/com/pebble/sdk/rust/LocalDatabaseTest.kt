package com.pebble.sdk.rust

import androidx.test.platform.app.InstrumentationRegistry
import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.fail
import org.junit.Test
import java.io.File
import java.util.UUID

class LocalDatabaseTest {
    @Test
    fun serviceErrorMakesItAcrossTheBridge() = runBlocking {
        PebbleService.open("https://example.test", "development", "PebbleTest/1.0", "en", false, byteArrayOf(), "/unused", byteArrayOf()).use { service ->
            try {
                service.call("listFunctions", byteArrayOf())
                fail("Expected an authentication error")
            } catch (error: ServiceException.Request) {
                assertEquals(401.toUShort(), error.failure.status)
                assertEquals("AUTH_REQUIRED", error.failure.code)
                assertEquals("[]", error.failure.fieldsJson)
            }
            try {
                service.activeReplica()
                fail("Expected an authentication error opening a replica")
            } catch (error: ServiceException.Request) {
                assertEquals("AUTH_REQUIRED", error.failure.code)
            }
        }
        Unit
    }

    @Test
    fun roundTrip() = runBlocking {
        val context = InstrumentationRegistry.getInstrumentation().targetContext
        val root = File(context.cacheDir, UUID.randomUUID().toString())
        try {
            LocalDatabase.open(File(root, "test.db").absolutePath, "test").use { database ->
                database.writeTransaction(listOf(
                    SqlStatement("CREATE TABLE todos (id INTEGER PRIMARY KEY, title TEXT)", emptyList()),
                    SqlStatement("INSERT INTO todos VALUES (?, ?)", listOf(
                        SqlValue.Integer(Long.MAX_VALUE), SqlValue.Text("飞行 🪴"),
                    )),
                ))
                val result = database.query(SqlStatement("SELECT id,title FROM todos", emptyList()))
                assertEquals(listOf("id", "title"), result.columns)
                assertEquals(listOf(listOf(SqlValue.Integer(Long.MAX_VALUE), SqlValue.Text("飞行 🪴"))), result.rows)
            }
        } finally {
            root.deleteRecursively()
        }
        Unit
    }
}
