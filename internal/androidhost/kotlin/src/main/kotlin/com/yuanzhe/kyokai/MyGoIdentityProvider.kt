package com.yuanzhe.kyokai

import android.content.ContentProvider
import android.content.ContentValues
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.database.Cursor
import android.net.Uri
import android.os.Binder
import android.os.Build
import android.os.Bundle
import android.provider.Settings
import org.json.JSONObject
import java.io.File
import javax.crypto.Mac
import javax.crypto.spec.SecretKeySpec

/**
 * Read-only exported ContentProvider (${applicationId}.mygo.netid) exposing
 * this device's NodeID consensus record strictly to verified official MyGo
 * sibling APKs.
 */
class MyGoIdentityProvider : ContentProvider() {
    override fun onCreate(): Boolean = true

    override fun query(
        uri: Uri,
        projection: Array<out String>?,
        selection: String?,
        selectionArgs: Array<out String>?,
        sortOrder: String?,
    ): Cursor? = null

    override fun getType(uri: Uri): String? = null
    override fun insert(uri: Uri, values: ContentValues?): Uri? = null
    override fun delete(uri: Uri, selection: String?, selectionArgs: Array<out String>?): Int = 0
    override fun update(
        uri: Uri,
        values: ContentValues?,
        selection: String?,
        selectionArgs: Array<out String>?,
    ): Int = 0

    override fun call(method: String, arg: String?, extras: Bundle?): Bundle {
        val ctx = context ?: throw SecurityException("MyGoIdentityProvider missing context")
        val callingUid = Binder.getCallingUid()
        if (MyGoCertAllowlist.verifyCallingUid(ctx, callingUid) == null) {
            throw SecurityException("MyGoIdentityProvider rejects unauthorized caller UID $callingUid")
        }
        val out = Bundle()
        if (method == MyGoIdentityConsensus.METHOD_GET_NODE_ID) {
            val rec = MyGoIdentityConsensus.readLocalValid(ctx)
            if (rec != null) {
                out.putString("node_id", rec.nodeId)
                out.putLong("created_at_ms", rec.createdAtMs)
                out.putString("package", ctx.packageName)
            }
        }
        return out
    }
}

/**
 * Decentralized Earliest-Timestamp-Wins NodeID consensus across official MyGo
 * sibling APKs discovered dynamically via ACTION_IDENTITY_PROVIDER, bound to
 * Settings.Secure.ANDROID_ID so cross-phone backup restores automatically
 * invalidate stale cached records.
 */
object MyGoIdentityConsensus {
    const val ACTION_IDENTITY_PROVIDER = "com.yuanzhe.mygo.action.IDENTITY_PROVIDER"
    const val AUTHORITY_SUFFIX = ".mygo.netid"
    const val METHOD_GET_NODE_ID = "get_node_id"
    const val FILE_NAME = "mygo_node_id.json"
    private const val DOMAIN_SEPARATOR = "mygo/node-id/v1"

    data class Record(
        val nodeId: String,
        val selfAndroidId: String,
        val createdAtMs: Long,
        val sourcePackage: String,
    )

    private val lock = Any()

    /** Reads this device's Settings.Secure.ANDROID_ID normalized to lowercase. */
    fun selfAndroidId(context: Context): String {
        return Settings.Secure.getString(context.contentResolver, Settings.Secure.ANDROID_ID)
            ?.trim()
            ?.lowercase()
            .orEmpty()
    }

    /** Returns the cached local Record only if it matches the current device's ANDROID_ID. */
    fun readLocalValid(context: Context): Record? {
        val aid = selfAndroidId(context)
        if (aid.isEmpty()) return null
        val file = File(context.filesDir, FILE_NAME)
        if (!file.isFile) return null
        return try {
            val obj = JSONObject(file.readText(Charsets.UTF_8))
            val nodeId = obj.optString("node_id", "").trim().lowercase()
            val storedAid = obj.optString("self_android_id", "").trim().lowercase()
            val createdAt = obj.optLong("created_at_ms", 0L)
            val srcPkg = obj.optString("source_package", context.packageName)
            if (storedAid == aid && isValidNodeIdHex(nodeId) && createdAt > 0L) {
                Record(nodeId, aid, createdAt, srcPkg)
            } else {
                null
            }
        } catch (_: Throwable) {
            null
        }
    }

    /**
     * Resolves and persists this device's canonical 16-hex NodeID via
     * Earliest-Timestamp-Wins consensus across local state and dynamically
     * discovered verified sibling providers.
     */
    fun resolve(context: Context): Record {
        synchronized(lock) {
            val aid = selfAndroidId(context)
            require(aid.isNotEmpty()) { "ANDROID_ID unavailable" }

            var best: Record? = readLocalValid(context)
            for ((pkg, authority) in discoverSiblingProviders(context)) {
                if (pkg == context.packageName) continue
                if (!MyGoCertAllowlist.verifyPackage(context, pkg)) continue
                val peer = querySibling(context, pkg, authority, aid) ?: continue
                if (isEarlier(peer, best)) {
                    best = peer
                }
            }

            if (best == null) {
                best = Record(
                    nodeId = deriveAndroidNodeId(aid),
                    selfAndroidId = aid,
                    createdAtMs = System.currentTimeMillis(),
                    sourcePackage = context.packageName,
                )
            }

            persistAtomic(context, best)
            return best
        }
    }

    private fun discoverSiblingProviders(context: Context): List<Pair<String, String>> {
        val pm = context.packageManager
        val intent = Intent(ACTION_IDENTITY_PROVIDER)
        val resolved = runCatching {
            if (Build.VERSION.SDK_INT >= 33) {
                pm.queryIntentContentProviders(intent, PackageManager.ResolveInfoFlags.of(0L))
            } else {
                @Suppress("DEPRECATION")
                pm.queryIntentContentProviders(intent, 0)
            }
        }.getOrDefault(emptyList())

        val seen = HashSet<String>()
        val out = ArrayList<Pair<String, String>>()
        for (ri in resolved) {
            val pi = ri.providerInfo ?: continue
            val pkg = pi.packageName ?: continue
            val auth = pi.authority?.split(';')?.firstOrNull()?.trim() ?: (pkg + AUTHORITY_SUFFIX)
            if (auth.isNotEmpty() && seen.add("$pkg|$auth")) {
                out.add(pkg to auth)
            }
        }
        return out
    }

    private fun querySibling(context: Context, pkg: String, authority: String, selfAid: String): Record? {
        return try {
            val uri = Uri.parse("content://$authority")
            val reply = context.contentResolver.call(uri, METHOD_GET_NODE_ID, null, null) ?: return null
            val nodeId = reply.getString("node_id")?.trim()?.lowercase().orEmpty()
            val createdAt = reply.getLong("created_at_ms", 0L)
            if (!isValidNodeIdHex(nodeId) || createdAt <= 0L) return null
            Record(nodeId, selfAid, createdAt, pkg)
        } catch (_: Throwable) {
            null
        }
    }

    private fun isEarlier(cand: Record, current: Record?): Boolean {
        if (current == null) return true
        if (cand.createdAtMs != current.createdAtMs) return cand.createdAtMs < current.createdAtMs
        return cand.nodeId < current.nodeId
    }

    private fun deriveAndroidNodeId(selfAid: String): String {
        val mac = Mac.getInstance("HmacSHA256")
        mac.init(SecretKeySpec(DOMAIN_SEPARATOR.toByteArray(Charsets.UTF_8), "HmacSHA256"))
        val digest = mac.doFinal("android\u0000$selfAid".toByteArray(Charsets.UTF_8))
        val out = digest.copyOfRange(0, 8)
        if (out.all { it == 0.toByte() }) {
            out[7] = 1
        }
        return out.joinToString("") { "%02x".format(it) }
    }

    private fun persistAtomic(context: Context, rec: Record) {
        val target = File(context.filesDir, FILE_NAME)
        val tmp = File(context.filesDir, ".$FILE_NAME.tmp")
        val json = JSONObject()
            .put("node_id", rec.nodeId)
            .put("self_android_id", rec.selfAndroidId)
            .put("created_at_ms", rec.createdAtMs)
            .put("source_package", rec.sourcePackage)
            .toString(2) + "\n"
        tmp.writeText(json, Charsets.UTF_8)
        if (!tmp.renameTo(target)) {
            target.writeText(json, Charsets.UTF_8)
            tmp.delete()
        }
    }

    private fun isValidNodeIdHex(s: String): Boolean {
        if (s.length != 16 || s == "0000000000000000") return false
        for (ch in s) {
            val ok = (ch in '0'..'9') || (ch in 'a'..'f')
            if (!ok) return false
        }
        return true
    }
}
