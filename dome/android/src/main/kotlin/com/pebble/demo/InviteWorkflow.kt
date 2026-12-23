package com.pebble.demo

import com.pebble.sdk.DatabaseRow
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.contentOrNull

internal const val InvitesTable = "withday_invites"
internal const val InviteCodePrefix = "withday:invite:v1:"
private val userIDPattern = Regex("[a-z0-9]{1,64}")

data class WorkspaceInvite(
    val id: String, val groupID: String, val userID: String, val inviterID: String,
    val groupName: String, val status: String,
) {
    // inviter_id is added by the server projection, never by local creation.
    val isPublished get() = inviterID.isNotEmpty()
}

internal fun inviteUserID(input: String, scanned: Boolean = false): String? {
    val trimmed = input.trim()
    if (scanned && !trimmed.startsWith(InviteCodePrefix)) return null
    return trimmed.removePrefix(InviteCodePrefix).takeIf(userIDPattern::matches)
}

internal fun inviteTargetError(id: String, ownID: String, invitations: List<WorkspaceInvite>): String? = when {
    id == ownID -> "不能邀请自己。"
    invitations.any { it.userID == id && it.status == "accepted" } -> "对方已经是这个分组的成员。"
    invitations.any { it.userID == id && it.status == "pending" } -> "已有待确认的邀请，无需重复发送。"
    else -> null
}

internal data class InviteRejection(
    val action: String, val code: String, val message: String, val txID: Long,
    val groupID: String?, val userID: String?,
) {
    val displayMessage: String
        get() = when (code) {
            "SYNC_DISABLED", "INVALID_COLLECTION" -> "当前连接的服务未启用分组邀请同步，请确认连接的是正确的开发环境。"
            "FORBIDDEN" -> "服务器拒绝了操作。请确认分组仍可用、名称未变更，或邀请尚未被处理。"
            else -> message
        }
}

internal fun readInviteRejections(failures: List<DatabaseRow>): Map<String, InviteRejection> = buildMap {
    for (row in failures) {
        val raw = (row["error"] as? JsonPrimitive)?.contentOrNull ?: continue
        val txID = (row["tx_id"] as? JsonPrimitive)?.contentOrNull?.toLongOrNull() ?: continue
        val details = runCatching { Json.parseToJsonElement(raw) as? JsonObject }.getOrNull()
        val code = (details?.get("code") as? JsonPrimitive)?.contentOrNull.orEmpty()
        val message = (details?.get("message") as? JsonPrimitive)?.contentOrNull ?: raw
        for (entry in (row["crud"] as? JsonArray).orEmpty()) {
            val change = entry as? JsonObject ?: continue
            if ((change["collection"] as? JsonPrimitive)?.contentOrNull != InvitesTable) continue
            val id = (change["row_id"] as? JsonPrimitive)?.contentOrNull ?: continue
            val action = (change["action"] as? JsonPrimitive)?.contentOrNull ?: continue
            val values = change["values"] as? JsonObject
            put(id, InviteRejection(action, code, message, txID,
                (values?.get("group_id") as? JsonPrimitive)?.contentOrNull,
                (values?.get("invited_user_id") as? JsonPrimitive)?.contentOrNull))
        }
    }
}
