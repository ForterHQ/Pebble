package com.pebble.demo

import kotlinx.serialization.json.Json
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import org.junit.Assert.*
import org.junit.Test

class InviteWorkflowTest {
    @Test fun userIDAndWithDayCodeUseTheSameTarget() {
        assertEquals("user123", inviteUserID(" user123\n"))
        assertEquals("user123", inviteUserID(InviteCodePrefix + "user123"))
        assertEquals("user123", inviteUserID(InviteCodePrefix + "user123", scanned = true))
        assertNotNull(inviteUserID("a".repeat(64)))
        assertNull(inviteUserID("a".repeat(65)))
        assertNull(inviteUserID("", scanned = true))
        assertNull(inviteUserID("user123", scanned = true))
        assertNull(inviteUserID("alice@example.com"))
        assertNull(inviteUserID("https://example.com/user123", scanned = true))
        assertNull(inviteUserID("withday:invite:v2:user123", scanned = true))
    }

    @Test fun preventsOnlySelfAndDuplicateActiveInvites() {
        val pending = WorkspaceInvite("i1", "group1", "user2", "", "家人", "pending")
        assertFalse(pending.isPublished)
        assertTrue(pending.copy(inviterID = "user1").isPublished)
        assertNotNull(inviteTargetError("user1", "user1", emptyList()))
        assertNotNull(inviteTargetError("user2", "user1", listOf(pending)))
        assertNotNull(inviteTargetError("user2", "user1", listOf(pending.copy(status = "accepted"))))
        assertNull(inviteTargetError("user3", "user1", listOf(pending)))
        for (status in listOf("declined", "cancelled", "revoked", "left")) {
            assertNull(inviteTargetError("user2", "user1", listOf(pending.copy(status = status))))
        }
    }

    @Test fun readsOnlyInvitationFailuresAndPreservesTheirKind() {
        val rows = Json.parseToJsonElement("""
          [
            {"tx_id":42,"error":"{\"code\":\"SYNC_DISABLED\",\"message\":\"Disabled\"}","crud":[
              {"collection":"todos","row_id":"t1","action":"PUT","values":{}},
              {"collection":"withday_invites","row_id":"i1","action":"PUT",
               "values":{"group_id":"g1","invited_user_id":"user2"}}
            ]},
            {"tx_id":43,"error":"rejected","crud":[
              {"collection":"withday_invites","row_id":"i2","action":"PATCH","values":{"status":"accepted"}}
            ]}
          ]
        """.trimIndent()).jsonArray.map { it.jsonObject.toMap() }
        val rejected = readInviteRejections(rows)
        assertEquals(setOf("i1", "i2"), rejected.keys)
        assertEquals(InviteRejection("PUT", "SYNC_DISABLED", "Disabled", 42, "g1", "user2"), rejected["i1"])
        assertEquals(InviteRejection("PATCH", "", "rejected", 43, null, null), rejected["i2"])
    }
}
