package com.pebble.sdk

import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.flow
import kotlinx.coroutines.flow.map
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive

enum class UserFetchPolicy(val wireName: String) {
    LocalOnly("localOnly"), RemoteOnly("remoteOnly"), RemoteAndStore("remoteAndStore"), CacheFirst("cacheFirst"),
}

@Serializable
data class UserProfile(
    val id: String,
    val name: String,
    val version: String,
    val avatarPath: String? = null,
    val avatarVersion: String? = null,
)

class UsersClient internal constructor(private val database: DatabaseClient) {
    suspend fun get(id: String, policy: UserFetchPolicy = UserFetchPolicy.CacheFirst): UserProfile? =
        getMany(listOf(id), policy)[id]

    suspend fun getMany(ids: Iterable<String>, policy: UserFetchPolicy = UserFetchPolicy.CacheFirst): Map<String, UserProfile> {
        val input = JsonObject(mapOf("ids" to JsonArray(ids.map(::JsonPrimitive)), "policy" to JsonPrimitive(policy.wireName)))
        val data = rust { database.replica().use { it.profiles(input.toString().encodeToByteArray()) } }
        return wire.decodeFromString<Map<String, UserProfile>>(data.decodeToString())
    }

    fun watchMany(ids: Iterable<String>) = flow {
        rust {
            val observation = database.replica().use { it.watchProfiles(ids.toList()) }
            observation.use { observer ->
                try {
                    while (true) {
                        val data = observer.next() ?: break
                        emit(wire.decodeFromString<Map<String, UserProfile>>(data.decodeToString()))
                    }
                } finally { observer.cancel() }
            }
        }
    }

    fun watch(id: String) = watchMany(listOf(id)).map { it[id] }.distinctUntilChanged()

    suspend fun avatar(profile: UserProfile, policy: UserFetchPolicy = UserFetchPolicy.CacheFirst): ByteArray? {
        val version = profile.avatarVersion ?: return null
        val input = stringBody("id" to profile.id, "version" to version, "policy" to policy.wireName)
        return rust { database.replica().use { it.profileAvatar(input.toString().encodeToByteArray()) } }
    }
}
