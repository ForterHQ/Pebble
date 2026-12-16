package com.pebble.sdk

import android.content.ContentProvider
import android.content.ContentValues
import android.content.Context
import android.database.ContentObserver
import android.database.Cursor
import android.net.Uri

/** Provides a private authority for ContentResolver notifications across app processes. */
class DatabaseChangeProvider : ContentProvider() {
    override fun onCreate() = true
    override fun getType(uri: Uri): String? = null
    override fun query(uri: Uri, projection: Array<out String>?, selection: String?, selectionArgs: Array<out String>?, sortOrder: String?): Cursor? = null
    override fun insert(uri: Uri, values: ContentValues?): Uri? = throw UnsupportedOperationException()
    override fun update(uri: Uri, values: ContentValues?, selection: String?, selectionArgs: Array<out String>?): Int = throw UnsupportedOperationException()
    override fun delete(uri: Uri, selection: String?, selectionArgs: Array<out String>?): Int = throw UnsupportedOperationException()
}

internal class DatabaseSignals(context: Context, identity: String, change: (Boolean) -> Unit) {
    private val resolver = context.contentResolver
    private val base = Uri.Builder().scheme("content").authority(context.packageName + ".pebble.changes").build()
    private val database = base.buildUpon().appendPath(identity).appendPath("data").build()
    private val settings = base.buildUpon().appendPath(identity).appendPath("settings").build()
    private val observer = object : ContentObserver(null) {
        override fun onChange(selfChange: Boolean, uri: Uri?) {
            if (!selfChange && uri != null) change(uri == settings)
        }
    }
    init {
        resolver.registerContentObserver(database, false, observer)
        resolver.registerContentObserver(settings, false, observer)
    }
    fun dataChanged() = resolver.notifyChange(database, observer, 0)
    fun settingChanged() = resolver.notifyChange(settings, observer, 0)
    fun close() = resolver.unregisterContentObserver(observer)
}
