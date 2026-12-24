package com.pebble.demo

import com.pebble.sdk.rust.demoInviteTargetError
import com.pebble.sdk.rust.demoParseInvite
import com.pebble.sdk.rust.InviteRejection as RustInviteRejection
import com.pebble.sdk.rust.WorkspaceInvite as RustWorkspaceInvite

data class WorkspaceInvite(
    val id: String, val groupID: String, val userID: String, val inviterID: String,
    val groupName: String, val status: String,
) {
    // inviter_id is added by the server projection, never by local creation.
    val isPublished get() = inviterID.isNotEmpty()
}

internal fun inviteUserID(input: String, scanned: Boolean = false) = demoParseInvite(input, scanned)

internal fun inviteTargetError(id: String, ownID: String, invitations: List<WorkspaceInvite>): String? =
    demoInviteTargetError(id, ownID, invitations.map {
        RustWorkspaceInvite(it.id, it.groupID, it.userID, it.inviterID, it.groupName, it.status)
    })

internal data class InviteRejection(
    val action: String, val code: String, val message: String, val txID: Long,
    val groupID: String?, val userID: String?,
) {
    constructor(value: RustInviteRejection) : this(
        value.action, value.code, value.message, value.txId, value.groupId, value.userId,
    )

    val displayMessage: String
        get() = when (code) {
            "SYNC_DISABLED", "INVALID_COLLECTION" -> "当前连接的服务未启用分组邀请同步，请确认连接的是正确的开发环境。"
            "FORBIDDEN" -> "服务器拒绝了操作。请确认分组仍可用、名称未变更，或邀请尚未被处理。"
            else -> message
        }
}
