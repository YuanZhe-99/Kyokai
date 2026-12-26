package com.yuanzhe.kyokai

import android.app.Activity
import android.app.Application
import android.content.ContentProvider
import android.content.ContentValues
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.content.pm.ProviderInfo
import android.database.Cursor
import android.net.Uri
import android.os.Binder
import android.os.Build
import android.os.Bundle
import android.os.SystemClock
import android.provider.Settings
import android.util.AtomicFile
import org.json.JSONException
import org.json.JSONObject
import java.io.File
import java.io.FileNotFoundException
import java.io.IOException
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.Executors
import java.util.concurrent.atomic.AtomicBoolean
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
    // Incoming Binder calls only take lock. Never hold it across sibling IPC.
    private val reconcileLock = Any()
    private var generation = 0L
    private var completedPasses = 0L
    private var pending = true
    private val listeners = CopyOnWriteArrayList<(String) -> Unit>()
    private val notifying = ThreadLocal<Boolean>()
    private val refreshExecutor by lazy {
        Executors.newSingleThreadExecutor { r -> Thread(r, "MyGoIdentity").apply { isDaemon = true } }
    }
    private var cachedRecord: Record? = null
    // Survives cache invalidation so a host can observe a change made by another writer.
    private var lastObservedNodeId: String? = null
    private var hasReconciled: Boolean = false
    private var lastReconcileElapsedMs: Long = 0L

    /**
     * Optional listener invoked outside internal locks whenever this app's local
     * NodeID converges to a different canonical 16-hex value.
     */
    @Volatile
    var onConverged: ((newNodeId: String) -> Unit)? = null

    /** Replaces the service host's single listener. */
    fun setOnConvergedListener(listener: ((String) -> Unit)?) { onConverged = listener }

    /** Registers an independent subscription without replacing the host callback. */
    fun addConvergenceListener(listener: (String) -> Unit): AutoCloseable {
        listeners.add(listener)
        return AutoCloseable { listeners.remove(listener) }
    }

    /** Reports a local-only record or an outstanding reconciliation, never authentication. */
    fun isConvergencePending(): Boolean = synchronized(lock) { pending }

    /** Schedules a worker refresh on resume, forcing the first visible pass. */
    fun watchActivityResumed(context: Context): AutoCloseable {
        val app = context.applicationContext as? Application ?: return AutoCloseable {}
        val closed = AtomicBoolean()
        val queued = AtomicBoolean()
        val first = AtomicBoolean(true)
        val cb = object : Application.ActivityLifecycleCallbacks {
            override fun onActivityResumed(activity: Activity) {
                if (closed.get() || !queued.compareAndSet(false, true)) return
                refreshExecutor.execute {
                    try {
                        if (!closed.get()) runCatching { resolve(app, first.getAndSet(false)) }
                    } finally {
                        queued.set(false)
                    }
                }
            }
            override fun onActivityCreated(activity: Activity, savedInstanceState: Bundle?) = Unit
            override fun onActivityStarted(activity: Activity) = Unit
            override fun onActivityPaused(activity: Activity) = Unit
            override fun onActivityStopped(activity: Activity) = Unit
            override fun onActivitySaveInstanceState(activity: Activity, outState: Bundle) = Unit
            override fun onActivityDestroyed(activity: Activity) = Unit
        }
        app.registerActivityLifecycleCallbacks(cb)
        return AutoCloseable {
            if (!closed.getAndSet(true)) app.unregisterActivityLifecycleCallbacks(cb)
        }
    }

    /** Clears the in-memory consensus cache and reconciliation cooldown. */
    fun invalidateCache() {
        synchronized(lock) {
            generation++
            pending = true
            cachedRecord = null
            hasReconciled = false
            lastReconcileElapsedMs = 0L
        }
    }

    /** Hosts call this after a package add, removal, or replacement event. */
    fun onPackagesChanged(context: Context) {
        val app = context.applicationContext ?: context
        invalidateCache()
        refreshExecutor.execute { runCatching { resolve(app) } }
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

    /** Service host alias for a call already authenticated by verifyCallingUid. */
    fun handleIncomingCall(context: Context, callerPackage: String, extras: Bundle?): Record? =
        handleGetNodeIdCall(context, callerPackage, extras)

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
        var adopted = false
        val winner: Record = synchronized(lock) {
            if (aid != selfAndroidId(context)) return null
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
                    adopted = true
                    local = callerRec
                }
            }

            if (existing == null || existing != local) {
                persistAtomicLocked(context, local)
                hasReconciled = false
                pending = true
                generation++
            }
            val previous = lastObservedNodeId ?: existing?.nodeId
            if (previous != local.nodeId && (previous != null || adopted)) notifyNodeId = local.nodeId
            lastObservedNodeId = local.nodeId
            cachedRecord = local
            local
        }

        notifyNodeId?.let { notifyConverged(it) }
        if (adopted && callerPackage != context.packageName) {
            val app = context.applicationContext ?: context
            refreshExecutor.execute { runCatching { resolve(app) } }
        }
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
    fun resolve(context: Context, force: Boolean = false): Record =
        resolveWithDiscovery(context, force, ::discoverCandidatePackages)

    /** Allows controlled package discovery in tests. Each owner still requires verification. */
    internal fun resolveWithDiscovery(
        context: Context,
        force: Boolean,
        discover: (Context) -> Set<String>,
    ): Record {
        // A synchronous Binder listener may re-enter while another app waits for its reply.
        if (notifying.get() == true) readLocalValid(context)?.let { return it }
        val before = synchronized(lock) { completedPasses }
        var changed: String? = null
        val result: Record = synchronized(reconcileLock) {
            var record: Record? = null
            while (record == null) {
                record = reconcile(context, force && before == completedPasses, discover) { changed = it }
            }
            checkNotNull(record)
        }
        if (changed == result.nodeId) notifyConverged(result.nodeId)
        return result
    }

    /** Runs one sweep and asks the caller to retry if an event invalidated its inputs. */
    private fun reconcile(
        context: Context,
        force: Boolean,
        discover: (Context) -> Set<String>,
        changed: (String) -> Unit,
    ): Record? {
        val aid = selfAndroidId(context)
        require(aid.isNotEmpty()) { "ANDROID_ID unavailable" }

        // Fast path: reuse in-memory consensus record within MIN_RECONCILE_INTERVAL_MS
        // unless force=true or ANDROID_ID changed (e.g. backup restore).
        val epoch: Long
        val initial: Record? = synchronized(lock) {
            val cached = cachedRecord
            if (!force && hasReconciled && cached != null && cached.selfAndroidId == aid) {
                val elapsed = SystemClock.elapsedRealtime() - lastReconcileElapsedMs
                if (elapsed in 0L until MIN_RECONCILE_INTERVAL_MS) {
                    return cached
                }
            }
            epoch = generation
            pending = true
            readLocalValidLocked(context, aid)
        }

        var best: Record? = initial
        val respondedPeers = ArrayList<Pair<String, Record>>()
        val candidates = discover(context)
        for (pkg in candidates) {
            if (synchronized(lock) { generation != epoch }) return null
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

        val finalBest: Record = synchronized(lock) {
            if (epoch != generation || selfAndroidId(context) != aid) return null
            val current = readLocalValidLocked(context, aid)
            val resolved = if (current != null && !isEarlier(candidate, current)) {
                current
            } else {
                candidate
            }
            if (current == null || current != resolved) {
                persistAtomicLocked(context, resolved)
            }
            val previous = lastObservedNodeId ?: current?.nodeId ?: initial?.nodeId
            if (previous != null && previous != resolved.nodeId) {
                changed(resolved.nodeId)
            }
            lastObservedNodeId = resolved.nodeId
            cachedRecord = resolved
            resolved
        }

        // Push the winning earlier record back to any sibling queried earlier in this
        // pass that still held a newer timestamp so all siblings converge immediately.
        var confirmed = respondedPeers.isNotEmpty() && respondedPeers.size == candidates.size
        for ((pkg, peerRec) in respondedPeers) {
            if (synchronized(lock) { generation != epoch }) return null
            if (isEarlier(finalBest, peerRec)) {
                val reply = querySibling(context, pkg, aid, finalBest)
                if (reply == null || reply.nodeId != finalBest.nodeId || reply.createdAtMs != finalBest.createdAtMs) {
                    confirmed = false
                }
            }
        }
        synchronized(lock) {
            if (epoch != generation || selfAndroidId(context) != aid) return null
            hasReconciled = true
            completedPasses++
            pending = !confirmed
            lastReconcileElapsedMs = SystemClock.elapsedRealtime()
        }
        return finalBest
    }

    /** Keep the expensive package query lazy and scoped to this discovery pass. */
    @Suppress("DEPRECATION")
    private fun discoverCandidatePackages(context: Context): Set<String> {
        val pm = context.packageManager
        return discoverProviders(
            context.packageName,
            queryAction = {
                val intent = Intent(ACTION_IDENTITY_PROVIDER)
                val resolved = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
                    pm.queryIntentContentProviders(intent, PackageManager.ResolveInfoFlags.of(0L))
                } else {
                    pm.queryIntentContentProviders(intent, 0)
                }
                resolved.mapNotNull { it.providerInfo }
            },
            resolveAuthority = { pm.resolveContentProvider(it, 0) },
            visibleProviders = {
                val installed = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
                    pm.getInstalledPackages(
                        PackageManager.PackageInfoFlags.of(PackageManager.GET_PROVIDERS.toLong()),
                    )
                } else {
                    pm.getInstalledPackages(PackageManager.GET_PROVIDERS)
                }
                installed.asSequence().flatMap { it.providers.orEmpty().asSequence() }
            },
            verifyPackage = { MyGoCertAllowlist.verifyPackage(context, it) },
        )
    }

    /** An enabled local provider missing from the action index signals a restricted OEM. */
    internal fun discoverProviders(
        self: String,
        queryAction: () -> List<ProviderInfo>,
        resolveAuthority: (String) -> ProviderInfo?,
        visibleProviders: () -> Sequence<ProviderInfo>,
        verifyPackage: (String) -> Boolean,
    ): Set<String> {
        val pkgs = LinkedHashSet<String>()
        fun canonical(info: ProviderInfo, pkg: String): Boolean =
            info.packageName == pkg && info.enabled && info.exported &&
                info.authority?.split(';')?.contains(pkg + AUTHORITY_SUFFIX) == true

        fun consider(info: ProviderInfo) {
            val pkg = info.packageName ?: return
            if (pkg != self && pkg !in pkgs && canonical(info, pkg) && verifyPackage(pkg)) {
                pkgs.add(pkg)
            }
        }

        try {
            val indexed = queryAction()
            indexed.forEach(::consider)
            if (pkgs.isNotEmpty() || indexed.any { canonical(it, self) }) return pkgs

            // Query-only hosts have no local declaration to establish an indexing failure.
            val owner = resolveAuthority(self + AUTHORITY_SUFFIX) ?: return pkgs
            if (!canonical(owner, self) || owner.name != MyGoIdentityProvider::class.java.name) return pkgs
            visibleProviders().forEach(::consider)
        } catch (_: RuntimeException) {
            // A denied or failed lookup never authorizes a broader query.
        }
        return pkgs
    }

    /** Checks the current authority owner before sending an offer and accepting a reply. */
    @Suppress("DEPRECATION")
    private fun querySibling(
        context: Context,
        pkg: String,
        selfAid: String,
        localRec: Record?,
    ): Record? {
        return try {
            val authority = pkg + AUTHORITY_SUFFIX
            fun trustedOwner(): Boolean {
                val owner = context.packageManager.resolveContentProvider(authority, 0) ?: return false
                return owner.exported && owner.enabled && owner.packageName == pkg &&
                    MyGoCertAllowlist.verifyPackage(context, pkg)
            }
            if (!trustedOwner()) return null
            val uri = Uri.parse("content://$authority")
            val extras = if (localRec != null && isValidNodeIdHex(localRec.nodeId) &&
                isPlausibleTimestamp(localRec.createdAtMs, System.currentTimeMillis())) {
                Bundle().apply {
                    putString(EXTRA_CALLER_NODE_ID, localRec.nodeId)
                    putLong(EXTRA_CALLER_CREATED_AT_MS, localRec.createdAtMs)
                }
            } else {
                null
            }
            val reply = context.contentResolver.call(uri, METHOD_GET_NODE_ID, null, extras) ?: return null
            if (!trustedOwner() || reply.getString("package", pkg) != pkg) return null
            val nodeId = reply.getString("node_id")?.trim()?.lowercase().orEmpty()
            val createdAt = reply.getLong("created_at_ms", 0L)
            val nowMs = System.currentTimeMillis()
            if (!isValidNodeIdHex(nodeId) || !isPlausibleTimestamp(createdAt, nowMs)) return null
            Record(nodeId, selfAid, createdAt, pkg)
        } catch (_: Throwable) {
            null
        }
    }

    /** Recover interrupted writes first. Preserve real I/O errors and quarantine invalid data. */
    private fun readLocalValidLocked(context: Context, aid: String): Record? {
        val file = File(context.filesDir, FILE_NAME)
        val text = try {
            AtomicFile(file).openRead().bufferedReader(Charsets.UTF_8).use { it.readText() }
        } catch (e: FileNotFoundException) {
            if (file.exists() || File(context.filesDir, "$FILE_NAME.bak").exists()) throw e
            return null
        }
        try {
            val obj = JSONObject(text)
            val nodeId = obj.optString("node_id", "").trim().lowercase()
            val storedAid = obj.optString("self_android_id", "").trim().lowercase()
            val createdAt = obj.optLong("created_at_ms", 0L)
            val srcPkg = obj.optString("source_package", context.packageName)
            if (storedAid == aid && isValidNodeIdHex(nodeId) && createdAt > 0L) {
                // Local wall time can move backwards. Never discard a valid local ID on rollback.
                return Record(nodeId, aid, createdAt, srcPkg)
            }
        } catch (_: JSONException) {
            // A malformed record follows the same isolation path as a restored record.
        }
        cachedRecord = null
        if (!file.renameTo(File(context.filesDir, "$FILE_NAME.invalid"))) {
            throw IOException("Cannot isolate invalid identity record")
        }
        return null
    }

    /** Delivers current changes outside locks and isolates host callback failures. */
    private fun notifyConverged(newNodeId: String) {
        if (synchronized(lock) { cachedRecord?.nodeId != newNodeId }) return
        val previous = notifying.get()
        notifying.set(true)
        try {
            onConverged?.let { runCatching { it(newNodeId) } }
            for (listener in listeners) runCatching { listener(newNodeId) }
        } finally {
            if (previous == null) notifying.remove() else notifying.set(previous)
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

    /** Publishes only a complete record and checks for silent finishWrite failures. */
    private fun persistAtomicLocked(context: Context, rec: Record) {
        val target = AtomicFile(File(context.filesDir, FILE_NAME))
        val json = JSONObject()
            .put("node_id", rec.nodeId)
            .put("self_android_id", rec.selfAndroidId)
            .put("created_at_ms", rec.createdAtMs)
            .put("source_package", rec.sourcePackage)
            .toString(2) + "\n"
        val stream = target.startWrite()
        try {
            stream.write(json.toByteArray(Charsets.UTF_8))
            stream.fd.sync()
            target.finishWrite(stream)
        } catch (t: Throwable) {
            target.failWrite(stream)
            throw t
        }
        if (readLocalValidLocked(context, rec.selfAndroidId) != rec) throw IOException("Identity commit failed")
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
