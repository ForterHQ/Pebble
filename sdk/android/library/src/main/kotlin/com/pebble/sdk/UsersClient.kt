package com.pebble.sdk

import android.database.sqlite.SQLiteDatabase
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.flow.transformLatest
import kotlinx.coroutines.flow.transformWhile
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.encodeToJsonElement
import java.io.File
import java.io.IOException

enum class UserFetchPolicy { LocalOnly, RemoteOnly, RemoteAndStore, CacheFirst }

@Serializable
@ConsistentCopyVisibility
data class UserProfile internal constructor(
    val id: String,
    val name: String,
    val version: String,
    val avatarPath: String? = null,
    val avatarVersion: String? = null,
)

@Serializable
private data class LookupInput(val users: List<Entry>) {
    @Serializable data class Entry(val id: String, val version: String? = null)
}

@Serializable
private data class LookupOutput(val users: List<Entry>) {
    @Serializable data class Entry(val id: String, val status: String, val profile: UserProfile? = null)
}

internal data class CachedUserProfile(val profile: UserProfile, val checked: Long)

private const val freshAge = 300_000L
private const val offlineAge = 86_400_000L
private val profileId = Regex("[a-z0-9]{1,64}")
private val profileVersion = Regex("[a-f0-9]{64}")

/** Signed display-profile reads and local observations for the current account. */
class UsersClient internal constructor(private val auth: AuthClient, private val database: DatabaseClient) {
    private val requests = Mutex()
    private val changes = MutableStateFlow(0L)

    suspend fun get(id: String, policy: UserFetchPolicy = UserFetchPolicy.CacheFirst): UserProfile? =
        getMany(listOf(id), policy)[id]

    /** Returns visible records keyed by ID. Up to 50 distinct IDs per call. */
    suspend fun getMany(ids: Iterable<String>, policy: UserFetchPolicy = UserFetchPolicy.CacheFirst): Map<String, UserProfile> {
        val unique = validate(ids)
        if (unique.isEmpty()) return emptyMap()
        val account = activeAccount()
        if (policy == UserFetchPolicy.LocalOnly) return load(unique, policy, account)
        return requests.withLock { load(unique, policy, account) }
    }

    private suspend fun load(ids: List<String>, policy: UserFetchPolicy, account: AccountKey): Map<String, UserProfile> {
        val store = policy != UserFetchPolicy.RemoteOnly
        val cached = if (store) database.withUserProfiles(account) { it.profiles(ids) } else emptyMap()
        if (policy == UserFetchPolicy.LocalOnly) return available(cached, offlineAge)
        val fresh = if (policy == UserFetchPolicy.CacheFirst) available(cached, freshAge) else emptyMap()
        val needed = ids.filterNot { it in fresh }
        if (needed.isEmpty()) return fresh
        val input = LookupInput(needed.map { id -> LookupInput.Entry(id, if (store) cached[id]?.profile?.version else null) })
        val request = auth.request("api/auth/v1/users/lookup", wire.encodeToJsonElement(input) as JsonObject)
        val data = try { auth.sendProfileRequest(request, account) }
        catch (error: Exception) {
            requireAccount(account)
            val transient = error is IOException || error is AuthAPIError && (error.status == 429 || error.status >= 500)
            val usable = available(cached, offlineAge)
            if (policy == UserFetchPolicy.CacheFirst && transient && usable.isNotEmpty()) return usable
            throw error
        }

        val response = wire.decodeFromString<LookupOutput>(data.decodeToString())
        val missing = needed.toMutableSet()
        val updated = mutableMapOf<String, UserProfile>()
        val removed = mutableListOf<String>()
        for (row in response.users) {
            if (!missing.remove(row.id)) throw PebbleException.InvalidResponse()
            when (row.status) {
                "updated" -> updated[row.id] = row.profile?.takeIf { it.id == row.id } ?: throw PebbleException.InvalidResponse()
                "unchanged" -> updated[row.id] = cached[row.id]?.profile?.takeIf { store } ?: throw PebbleException.InvalidResponse()
                "unavailable" -> removed.add(row.id)
                else -> throw PebbleException.InvalidResponse()
            }
        }
        if (missing.isNotEmpty()) throw PebbleException.InvalidResponse()
        requireAccount(account)
        if (store || removed.isNotEmpty()) {
            database.withUserProfiles(account) {
                it.store(if (store) updated.values else emptyList(), removed, System.currentTimeMillis())
            }
            changes.update { it + 1 }
        }
        return fresh + updated
    }

    fun watch(id: String): Flow<UserProfile?> = watchMany(listOf(id)).map { it[id] }.distinctUntilChanged()

    /** Observes local snapshots. Call getMany to refresh from the server. */
    @OptIn(ExperimentalCoroutinesApi::class)
    fun watchMany(ids: Iterable<String>): Flow<Map<String, UserProfile>> = kotlinx.coroutines.flow.flow {
        val unique = validate(ids)
        val account = activeAccount()
        combine(auth.states.map { it.account }.distinctUntilChanged(), changes) { current, _ -> current == account }
            .transformWhile { active -> emit(active); active }
            .transformLatest { active ->
                if (!active) {
                    emit(emptyMap())
                } else {
                    val cached = try { database.withUserProfiles(account) { it.profiles(unique) } }
                    catch (_: PebbleException.AccountMismatch) { emit(emptyMap()); return@transformLatest }
                    while (auth.states.value.account == account) {
                        val visible = available(cached, offlineAge)
                        emit(visible)
                        val oldest = visible.keys.minOfOrNull { cached.getValue(it).checked } ?: break
                        delay((oldest + offlineAge - System.currentTimeMillis()).coerceAtLeast(1))
                    }
                }
            }.distinctUntilChanged().collect { emit(it) }
    }

    /** Downloads the versioned avatar using the signed transport. */
    suspend fun avatar(profile: UserProfile, policy: UserFetchPolicy = UserFetchPolicy.CacheFirst): ByteArray? {
        val version = profile.avatarVersion ?: return null
        require(profileId.matches(profile.id) && profileVersion.matches(version))
        val account = activeAccount()
        if (policy == UserFetchPolicy.LocalOnly || policy == UserFetchPolicy.CacheFirst) {
            val cached = database.withUserProfiles(account) {
                it.avatar(profile.id, version, System.currentTimeMillis() - offlineAge)
            }
            if (cached != null || policy == UserFetchPolicy.LocalOnly) return cached
        }
        val bytes = try {
            auth.sendProfileRequest(auth.request("api/auth/v1/users/${profile.id}/avatar/$version"), account)
        } catch (error: AuthAPIError) {
            requireAccount(account)
            if (error.code == "AVATAR_NOT_FOUND") return null
            throw error
        }
        requireAccount(account)
        if (policy != UserFetchPolicy.RemoteOnly && bytes.size <= (1 shl 20)) {
            database.withUserProfiles(account) { it.storeAvatar(profile.id, version, bytes) }
        }
        return bytes
    }

    private fun activeAccount(): AccountKey = auth.states.value.account ?: throw PebbleException.Unauthenticated()

    private fun requireAccount(account: AccountKey) {
        if (auth.states.value.account != account) throw PebbleException.AccountMismatch()
    }

    private fun validate(ids: Iterable<String>): List<String> = ids.distinct().also { unique ->
        require(unique.size <= 50 && unique.all(profileId::matches)) { "Provide up to 50 valid user IDs" }
    }

    private fun available(cached: Map<String, CachedUserProfile>, age: Long): Map<String, UserProfile> {
        val cutoff = System.currentTimeMillis() - age
        return cached.filterValues { it.checked > cutoff }.mapValues { it.value.profile }
    }
}

internal class UserProfileCache private constructor(private val db: SQLiteDatabase) : AutoCloseable {
    companion object {
        fun open(path: File): UserProfileCache {
            val db = SQLiteDatabase.openDatabase(path.path, null, SQLiteDatabase.OPEN_READWRITE or SQLiteDatabase.ENABLE_WRITE_AHEAD_LOGGING)
            try {
                db.execSQL("""
                    CREATE TABLE IF NOT EXISTS pebble_user_profiles (
                      id TEXT PRIMARY KEY, profile TEXT NOT NULL, checked INTEGER NOT NULL,
                      avatar_version TEXT, avatar BLOB
                    )
                """.trimIndent())
                return UserProfileCache(db)
            } catch (error: Throwable) {
                db.close()
                throw error
            }
        }
    }

    fun profiles(ids: List<String>): Map<String, CachedUserProfile> {
        if (ids.isEmpty()) return emptyMap()
        val placeholders = ids.joinToString(",") { "?" }
        return db.rawQuery("SELECT profile, checked FROM pebble_user_profiles WHERE id IN ($placeholders)", ids.toTypedArray()).use { rows ->
            buildMap {
                while (rows.moveToNext()) {
                    val profile = wire.decodeFromString<UserProfile>(rows.getString(0))
                    put(profile.id, CachedUserProfile(profile, rows.getLong(1)))
                }
            }
        }
    }

    fun avatar(id: String, version: String, cutoff: Long): ByteArray? =
        db.rawQuery("SELECT avatar FROM pebble_user_profiles WHERE id=? AND avatar_version=? AND checked>?",
            arrayOf(id, version, cutoff.toString())).use { row ->
            if (row.moveToFirst() && !row.isNull(0)) row.getBlob(0) else null
        }

    fun storeAvatar(id: String, version: String, bytes: ByteArray) {
        db.execSQL("UPDATE pebble_user_profiles SET avatar=? WHERE id=? AND avatar_version=?", arrayOf(bytes, id, version))
    }

    fun store(profiles: Collection<UserProfile>, removed: List<String>, checked: Long) {
        db.beginTransactionNonExclusive()
        try {
            for (id in removed) db.delete("pebble_user_profiles", "id=?", arrayOf(id))
            for (profile in profiles) {
                val json = wire.encodeToString(profile)
                // UPDATE plus INSERT OR IGNORE also supports Android 8's SQLite.
                db.execSQL("""
                    UPDATE pebble_user_profiles SET profile=?, checked=?,
                      avatar=CASE WHEN avatar_version IS ? THEN avatar END, avatar_version=? WHERE id=?
                """.trimIndent(), arrayOf<Any?>(json, checked, profile.avatarVersion, profile.avatarVersion, profile.id))
                db.execSQL("INSERT OR IGNORE INTO pebble_user_profiles(id, profile, checked, avatar_version) VALUES (?,?,?,?)",
                    arrayOf<Any?>(profile.id, json, checked, profile.avatarVersion))
            }
            db.setTransactionSuccessful()
        } finally { db.endTransaction() }
    }

    override fun close() = db.close()
}
