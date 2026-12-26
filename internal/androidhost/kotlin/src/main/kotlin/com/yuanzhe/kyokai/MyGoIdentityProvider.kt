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
import android.os.SystemClock
import android.provider.Settings
import org.json.JSONObject
import java.io.File
import javax.crypto.Mac
import javax.crypto.spec.SecretKeySpec

/**
 * Exported ContentProvider (${applicationId}.mygo.netid) exposing this app's
 * NodeID consensus record and performing bidirectional Earliest-Timestamp-Wins
 * convergence strictly with certificate-verified official MyGo sibling APKs.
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
        val callerPkg = MyGoCertAllowlist.verifyCallingUid(ctx, callingUid)
            ?: throw SecurityException("MyGoIdentityProvider rejects unauthorized caller UID $callingUid")
        val out = Bundle()
        if (method == MyGoIdentityConsensus.METHOD_GET_NODE_ID) {
            val token = Binder.clearCallingIdentity()
            val rec = try {
                MyGoIdentityConsensus.handleGetNodeIdCall(ctx, callerPkg, extras)
            } finally {
                Binder.restoreCallingIdentity(token)
            }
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
 * Decentralized bidirectional Earliest-Timestamp-Wins NodeID consensus across
 * official MyGo sibling APKs, bound to each app's own Settings.Secure.ANDROID_ID
 * so cross-phone backup restores automatically invalidate stale local cache files.
 */
object MyGoIdentityConsensus {
    const val AUTHORITY_SUFFIX = ".mygo.netid"
    const val ACTION_IDENTITY_PROVIDER = "com.yuanzhe.mygo.action.IDENTITY_PROVIDER"
    const val METHOD_GET_NODE_ID = "get_node_id"
    const val EXTRA_CALLER_NODE_ID = "caller_node_id"
    const val EXTRA_CALLER_CREATED_AT_MS = "caller_created_at_ms"
    const val MAX_FUTURE_SKEW_MS = 5L * 60L * 1000L
    const val MIN_RECONCILE_INTERVAL_MS = 10L * 60L * 1000L
    const val FILE_NAME = "mygo_node_id.json"
    private const val DOMAIN_SEPARATOR = "mygo/node-id/v1"

    data class Record(
        val nodeId: String,
        val selfAndroidId: String,
        val createdAtMs: Long,
        val sourcePackage: String,
    )

    private val lock = Any()
    private var cachedRecord: Record? = null
    private var hasReconciled: Boolean = false
    private var lastReconcileElapsedMs: Long = 0L

    /**
     * Optional listener invoked outside internal locks whenever this app's local
     * NodeID converges to a different canonical 16-hex value.
     */
    @Volatile
    var onConverged: ((newNodeId: String) -> Unit)? = null

    /** Clears the in-memory consensus cache and reconciliation cooldown. */
    fun invalidateCache() {
        synchronized(lock) {
            cachedRecord = null
            hasReconciled = false
            lastReconcileElapsedMs = 0L
        }
    }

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
        return synchronized(lock) {
            val cached = cachedRecord
            if (cached != null && cached.selfAndroidId == aid) {
                return@synchronized cached
            }
            readLocalValidLocked(context, aid)?.also { cachedRecord = it }
        }
    }

    /**
     * Handles an authenticated sibling ContentProvider.call(METHOD_GET_NODE_ID)
     * request. Ensures a valid local record exists (deriving and persisting one
     * if missing), compares against any valid caller record in extras (guarded
     * against far-future timestamps beyond now + 5min), atomically adopts and
     * persists the earlier record bound to THIS app's own ANDROID_ID, and fires
     * onConverged when the local NodeID changes.
     */
    internal fun handleGetNodeIdCall(
        context: Context,
        callerPackage: String,
        extras: Bundle?,
    ): Record? {
        val aid = selfAndroidId(context)
        if (aid.isEmpty()) return null

        val rawCallerNodeId = extras?.getString(EXTRA_CALLER_NODE_ID)?.trim()?.lowercase().orEmpty()
        val callerCreatedAt = extras?.getLong(EXTRA_CALLER_CREATED_AT_MS, 0L) ?: 0L

        var notifyNodeId: String? = null
        val winner: Record = synchronized(lock) {
            val nowMs = System.currentTimeMillis()
            val existing = readLocalValidLocked(context, aid)
            var local = existing ?: Record(
                nodeId = deriveAndroidNodeId(aid),
                selfAndroidId = aid,
                createdAtMs = nowMs,
                sourcePackage = context.packageName,
            )

            if (isValidNodeIdHex(rawCallerNodeId) && isPlausibleTimestamp(callerCreatedAt, nowMs)) {
                val callerRec = Record(
                    nodeId = rawCallerNodeId,
                    selfAndroidId = aid,
                    createdAtMs = callerCreatedAt,
                    sourcePackage = callerPackage,
                )
                if (isEarlier(callerRec, local)) {
                    local = callerRec
                    if (existing == null || existing.nodeId != local.nodeId) {
                        notifyNodeId = local.nodeId
                    }
                }
            }

            if (existing == null || existing != local) {
                persistAtomicLocked(context, local)
            }
            cachedRecord = local
            local
        }

        notifyNodeId?.let { notifyConverged(it) }
        return winner
    }

    /**
     * Resolves and persists this phone's canonical 16-hex NodeID via bidirectional
     * Earliest-Timestamp-Wins consensus across local state and dynamically
     * discovered, certificate-verified official MyGo sibling providers.
     *
     * To avoid repeated PackageManager and ContentResolver work on Binder calls or
     * rapid Activity transitions, successful reconciliations are cached in memory
     * for MIN_RECONCILE_INTERVAL_MS (10 minutes) unless force is true or ANDROID_ID changes.
     */
    @JvmOverloads
    fun resolve(context: Context, force: Boolean = false): Record {
        val aid = selfAndroidId(context)
        require(aid.isNotEmpty()) { "ANDROID_ID unavailable" }

        // Fast path: reuse in-memory consensus record within MIN_RECONCILE_INTERVAL_MS
        // unless force=true or ANDROID_ID changed (e.g. backup restore).
        val initial: Record? = synchronized(lock) {
            val cached = cachedRecord
            if (!force && hasReconciled && cached != null && cached.selfAndroidId == aid) {
                val elapsed = SystemClock.elapsedRealtime() - lastReconcileElapsedMs
                if (elapsed in 0L until MIN_RECONCILE_INTERVAL_MS) {
                    return cached
                }
            }
            readLocalValidLocked(context, aid)
        }

        var best: Record? = initial
        val respondedPeers = ArrayList<Pair<String, Record>>()
        for (pkg in discoverCandidatePackages(context)) {
            if (pkg == context.packageName) continue
            if (!MyGoCertAllowlist.verifyPackage(context, pkg)) continue
            val peer = querySibling(context, pkg, aid, best) ?: continue
            respondedPeers.add(pkg to peer)
            if (isEarlier(peer, best)) {
                best = peer
            }
        }

        val candidate = best ?: Record(
            nodeId = deriveAndroidNodeId(aid),
            selfAndroidId = aid,
            createdAtMs = System.currentTimeMillis(),
            sourcePackage = context.packageName,
        )

        var notifyNodeId: String? = null
        val finalBest: Record = synchronized(lock) {
            val current = readLocalValidLocked(context, aid)
            val resolved = if (current != null && !isEarlier(candidate, current)) {
                current
            } else {
                candidate
            }
            if (current == null || current != resolved) {
                persistAtomicLocked(context, resolved)
            }
            if (current != null && current.nodeId != resolved.nodeId) {
                notifyNodeId = resolved.nodeId
            }
            cachedRecord = resolved
            hasReconciled = true
            lastReconcileElapsedMs = SystemClock.elapsedRealtime()
            resolved
        }

        notifyNodeId?.let { notifyConverged(it) }

        // Push the winning earlier record back to any sibling queried earlier in this
        // pass that still held a newer timestamp so all siblings converge immediately.
        for ((pkg, peerRec) in respondedPeers) {
            if (isEarlier(finalBest, peerRec)) {
                querySibling(context, pkg, aid, finalBest)
            }
        }

        return finalBest
    }

    @Suppress("DEPRECATION")
    private fun discoverCandidatePackages(context: Context): Set<String> {
        val pkgs = LinkedHashSet<String>(MyGoCertAllowlist.officialPackages)
        val pm = context.packageManager

        // 1. Standard intent-filter provider discovery.
        try {
            val intent = Intent(ACTION_IDENTITY_PROVIDER)
            val resolved = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
                pm.queryIntentContentProviders(
                    intent,
                    PackageManager.ResolveInfoFlags.of(0L),
                )
            } else {
                pm.queryIntentContentProviders(intent, 0)
            }
            for (ri in resolved) {
                val pkg = ri.providerInfo?.packageName?.trim().orEmpty()
                if (pkg.isNotEmpty()) {
                    pkgs.add(pkg)
                }
            }
        } catch (_: Throwable) {
        }

        // 2. Fallback scan of visible packages' providers whose authority ends with
        // ".mygo.netid", covering OEM Android ROMs that do not index <intent-filter>
        // entries on <provider> components.
        try {
            val installed = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
                pm.getInstalledPackages(
                    PackageManager.PackageInfoFlags.of(PackageManager.GET_PROVIDERS.toLong()),
                )
            } else {
                pm.getInstalledPackages(PackageManager.GET_PROVIDERS)
            }
            for (pkgInfo in installed) {
                val providers = pkgInfo.providers ?: continue
                for (provider in providers) {
                    if (!provider.exported) continue
                    val authorities = provider.authority?.split(';') ?: continue
                    val hasNetIdAuthority = authorities.any { raw ->
                        val auth = raw.trim()
                        auth.endsWith(AUTHORITY_SUFFIX) && auth.length > AUTHORITY_SUFFIX.length
                    }
                    if (hasNetIdAuthority) {
                        val pkg = (provider.packageName ?: pkgInfo.packageName).trim()
                        if (pkg.isNotEmpty()) {
                            pkgs.add(pkg)
                        }
                    }
                }
            }
        } catch (_: Throwable) {
        }

        return pkgs
    }

    private fun querySibling(
        context: Context,
        pkg: String,
        selfAid: String,
        localRec: Record?,
    ): Record? {
        return try {
            val authority = pkg + AUTHORITY_SUFFIX
            val uri = Uri.parse("content://$authority")
            val extras = if (localRec != null && isValidNodeIdHex(localRec.nodeId) && localRec.createdAtMs > 0L) {
                Bundle().apply {
                    putString(EXTRA_CALLER_NODE_ID, localRec.nodeId)
                    putLong(EXTRA_CALLER_CREATED_AT_MS, localRec.createdAtMs)
                }
            } else {
                null
            }
            val reply = context.contentResolver.call(uri, METHOD_GET_NODE_ID, null, extras) ?: return null
            val nodeId = reply.getString("node_id")?.trim()?.lowercase().orEmpty()
            val createdAt = reply.getLong("created_at_ms", 0L)
            val nowMs = System.currentTimeMillis()
            if (!isValidNodeIdHex(nodeId) || !isPlausibleTimestamp(createdAt, nowMs)) return null
            Record(nodeId, selfAid, createdAt, pkg)
        } catch (_: Throwable) {
            null
        }
    }

    private fun readLocalValidLocked(context: Context, aid: String): Record? {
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

    private fun notifyConverged(newNodeId: String) {
        val listener = onConverged ?: return
        try {
            listener(newNodeId)
        } catch (_: Throwable) {
        }
    }

    private fun isPlausibleTimestamp(createdAtMs: Long, nowMs: Long): Boolean {
        if (createdAtMs <= 0L) return false
        if (createdAtMs > nowMs && createdAtMs - nowMs > MAX_FUTURE_SKEW_MS) return false
        return true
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

    private fun persistAtomicLocked(context: Context, rec: Record) {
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
