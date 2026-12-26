package com.yuanzhe.kyokai

import android.app.Activity
import android.app.Application
import android.content.ComponentName
import android.content.Context
import android.content.Intent
import android.content.ServiceConnection
import android.os.Binder
import android.os.Bundle
import android.os.Handler
import android.os.IBinder
import android.os.Looper
import android.os.Parcel
import android.os.ParcelFileDescriptor
import android.os.Parcelable
import android.os.SystemClock
import android.system.Os
import android.system.OsConstants
import java.io.FileDescriptor
import java.io.IOException
import java.net.SocketTimeoutException
import java.util.concurrent.ArrayBlockingQueue
import java.util.concurrent.CountDownLatch
import java.util.concurrent.RejectedExecutionException
import java.util.concurrent.ThreadFactory
import java.util.concurrent.ThreadPoolExecutor
import java.util.concurrent.TimeUnit

/** Wire constants shared by BridgeService (server) and MyGoBridgeClient (client). */
object MyGoBridgeProtocol {
    const val ACTION_BRIDGE = "com.yuanzhe.easytiermygo.action.MYGO_NETBRIDGE"
    const val HUB_PACKAGE = "com.yuanzhe.easytiermygo"
    const val HUB_SERVICE = "com.yuanzhe.easytiermygo.BridgeService"
    const val INTERFACE_DESCRIPTOR = "com.yuanzhe.easytiermygo.IMyGoNetBridge"
    const val TX_OPEN_SOCKETPAIR = IBinder.FIRST_CALL_TRANSACTION
    const val DEFAULT_IDLE_UNBIND_DELAY_MS = 15_000L
    private const val HUB_INSTALLED_POSITIVE_TTL_MS = 60_000L
    private const val HUB_INSTALLED_NEGATIVE_TTL_MS = 10_000L

    private val installCacheLock = Any()
    private var cachedInstalled: Boolean = false
    private var cachedInstalledAtMs: Long = 0L
    private var hasCachedInstalled: Boolean = false
    private var installGeneration = 0L

    /**
     * Fast cached check reporting whether the signed official Easytier-MyGo hub
     * package is installed without calling bindService(BIND_AUTO_CREATE).
     */
    @JvmOverloads
    fun isHubInstalled(context: Context, forceRefresh: Boolean = false): Boolean {
        val now = SystemClock.elapsedRealtime()
        val generation = synchronized(installCacheLock) {
            if (!forceRefresh && hasCachedInstalled) {
                val ttl = if (cachedInstalled) HUB_INSTALLED_POSITIVE_TTL_MS else HUB_INSTALLED_NEGATIVE_TTL_MS
                val age = now - cachedInstalledAtMs
                if (age in 0L until ttl) {
                    return cachedInstalled
                }
            }
            ++installGeneration
        }
        val installed = MyGoCertAllowlist.verifyPackage(context.applicationContext ?: context, HUB_PACKAGE)
        synchronized(installCacheLock) {
            if (generation != installGeneration) return installed
            cachedInstalled = installed
            cachedInstalledAtMs = SystemClock.elapsedRealtime()
            hasCachedInstalled = true
        }
        return installed
    }

    /** Clears the cached hub installation status (e.g. when returning to foreground). */
    fun invalidateHubInstalledCache() {
        synchronized(installCacheLock) {
            installGeneration++
            hasCachedInstalled = false
            cachedInstalledAtMs = 0L
        }
    }
}

/**
 * Reusable server-side Binder for Easytier-MyGo's BridgeService.
 * Verifies Binder.getCallingUid() against MyGoCertAllowlist, rejects oneway
 * calls without a reply Parcel, creates an AF_UNIX SOCK_STREAM Os.socketpair
 * (zero localhost TCP ports), hands one detached FD to Go's bridge.Server.ServeConn,
 * and returns the peer FD to the caller without leaking descriptors on error.
 * onAccepted owns the detached server FD on normal return. A throwing callback
 * must leave the FD untouched so the Binder can reclaim it exactly once.
 *
 * Battery note: Hubs should NOT run cross-APK NodeID consensus reconciliation inside
 * every TX_OPEN_SOCKETPAIR call; rely on MyGoIdentityConsensus.resolve() startup +
 * 10-minute cooldown instead.
 */
class MyGoBridgeBinder(
    private val context: Context,
    private val onAccepted: (fd: Int, callerUid: Int, callerPackage: String) -> Unit,
) : Binder() {
    override fun onTransact(code: Int, data: Parcel, reply: Parcel?, flags: Int): Boolean {
        if (code != MyGoBridgeProtocol.TX_OPEN_SOCKETPAIR) {
            return super.onTransact(code, data, reply, flags)
        }
        // Reject FLAG_ONEWAY calls that supply no reply Parcel before allocating FDs.
        if (reply == null || (flags and IBinder.FLAG_ONEWAY) != 0) {
            return false
        }
        data.enforceInterface(MyGoBridgeProtocol.INTERFACE_DESCRIPTOR)
        val callingUid = Binder.getCallingUid()
        val callerPkg = MyGoCertAllowlist.verifyCallingUid(context, callingUid)
            ?: throw SecurityException("BridgeService rejects unauthorized caller UID $callingUid")

        val fd0 = FileDescriptor()
        val fd1 = FileDescriptor()
        Os.socketpair(OsConstants.AF_UNIX, OsConstants.SOCK_STREAM, 0, fd0, fd1)

        var serverPfd: ParcelFileDescriptor? = null
        var clientPfd: ParcelFileDescriptor? = null
        var detachedServerFd = -1
        var acceptedOk = false
        try {
            try {
                serverPfd = ParcelFileDescriptor.dup(fd0)
                clientPfd = ParcelFileDescriptor.dup(fd1)
            } finally {
                runCatching { Os.close(fd0) }
                runCatching { Os.close(fd1) }
            }

            val sp = checkNotNull(serverPfd)
            val cp = checkNotNull(clientPfd)
            detachedServerFd = sp.detachFd()
            onAccepted(detachedServerFd, callingUid, callerPkg)
            acceptedOk = true
            reply.writeNoException()
            reply.writeInt(1)
            cp.writeToParcel(reply, Parcelable.PARCELABLE_WRITE_RETURN_VALUE)
        } catch (t: Throwable) {
            if (!acceptedOk && detachedServerFd >= 0) {
                runCatching { ParcelFileDescriptor.adoptFd(detachedServerFd).close() }
            }
            throw t
        } finally {
            if (detachedServerFd < 0) {
                runCatching { serverPfd?.close() }
            }
            runCatching { clientPfd?.close() }
        }
        return true
    }
}

/**
 * Lifecycle-aware client helper that binds Easytier-MyGo's exported BridgeService
 * on demand and acquires detached AF_UNIX socketpair FDs for Go's androidbridge.ConnFromFD.
 *
 * When attached via attachLifecycle(app), leaving the foreground with
 * keepAliveInBackground == false automatically schedules close() (unbindService)
 * after idleUnbindDelayMs (default 15s) and rejects background wake-binds while idle
 * unless explicitly requested, allowing Easytier-MyGo to enter zero-power StateStandby
 * and Android's Cached-App Freezer to freeze the backgrounded app at 0% CPU.
 */
class MyGoBridgeClient internal constructor(
    private val appContext: Context,
    private val idleUnbindDelayMs: Long,
    private val installedHint: (Boolean) -> Boolean,
    private val verifyHub: () -> MyGoCertAllowlist.Installation?,
) {
    /** Uses installation TTLs for discovery and fresh signer verification on every bind. */
    @JvmOverloads
    constructor(context: Context, idleUnbindDelayMs: Long = MyGoBridgeProtocol.DEFAULT_IDLE_UNBIND_DELAY_MS) :
        this(context.applicationContext ?: context, idleUnbindDelayMs, hubVerifier(context.applicationContext ?: context),
            installationVerifier(context.applicationContext ?: context))

    private companion object {
        /** Retains only application context across Activity recreation. */
        fun hubVerifier(app: Context): (Boolean) -> Boolean = { fresh ->
            MyGoBridgeProtocol.isHubInstalled(app, fresh)
        }
        fun installationVerifier(app: Context): () -> MyGoCertAllowlist.Installation? = {
            MyGoCertAllowlist.verifiedInstallation(app, MyGoBridgeProtocol.HUB_PACKAGE)
        }
    }
    private val mainHandler = Handler(Looper.getMainLooper())
    private val stateLock = Any()
    // Binder transactions cannot be interrupted. Bound both the worker count and backlog.
    private val opens = ThreadPoolExecutor(
        1, 1, 30L, TimeUnit.SECONDS, ArrayBlockingQueue<Runnable>(16),
        ThreadFactory { Thread(it, "mygo-bridge-open").apply { isDaemon = true } },
    ).apply { allowCoreThreadTimeOut(true) }
    private val pending = mutableSetOf<Open>()

    private var generation = 0L
    private var connection: Binding? = null

    private var attachedApp: Application? = null
    private var lifecycleCallbacks: Application.ActivityLifecycleCallbacks? = null
    private var onForegroundChangedCallback: ((Boolean) -> Unit)? = null
    private var autoIdleUnbindEnabled: Boolean = false
    private var startedCount: Int = 0
    private var keepAliveInBackground: Boolean = false
    private var idleSuspended: Boolean = false

    private var idleUnbindRunnable: Runnable? = null

    /**
     * Attaches ActivityLifecycleCallbacks to track foreground visibility (startedCount > 0)
     * and notify onForegroundChanged on foreground/background transitions.
     *
     * Single-source-of-truth lifecycle rule:
     * - When onForegroundChanged is provided (wiring to Go's bridge.Manager.SetForeground),
     *   autoIdleUnbind defaults to false so Go's bridge.Manager owns IdleGrace, ActiveLeases,
     *   BackgroundPolicy, and EnsureAwake and calls close() via OnIdleSuspend only when truly
     *   idle (avoiding split-brain unbinds during active background transfers).
     * - When onForegroundChanged is null (standalone Kotlin usage) or autoIdleUnbind is true,
     *   starting invisible or leaving foreground without background keep-alive schedules close()
     *   (unbindService) after idleUnbindDelayMs and rejects unsolicited background wake-binds
     *   until foreground resumes, wake() is called, or allowBackgroundWake = true is passed.
     *   Accepted opens defer the idle interval until the last caller finishes its handoff.
     */
    @JvmOverloads
    fun attachLifecycle(
        app: Application,
        onForegroundChanged: ((Boolean) -> Unit)? = null,
        initiallyForeground: Boolean = false,
        autoIdleUnbind: Boolean = (onForegroundChanged == null),
    ) {
        detachLifecycle()
        val callbacks = object : Application.ActivityLifecycleCallbacks {
            override fun onActivityCreated(activity: Activity, savedInstanceState: Bundle?) = Unit
            override fun onActivityResumed(activity: Activity) = Unit
            override fun onActivityPaused(activity: Activity) = Unit
            override fun onActivitySaveInstanceState(activity: Activity, outState: Bundle) = Unit
            override fun onActivityDestroyed(activity: Activity) = Unit

            override fun onActivityStarted(activity: Activity) {
                var notifyFg: ((Boolean) -> Unit)? = null
                synchronized(stateLock) {
                    if (lifecycleCallbacks !== this) return
                    val wasVisible = startedCount > 0
                    startedCount++
                    if (!wasVisible) {
                        idleSuspended = false
                        cancelIdleUnbindLocked()
                        notifyFg = onForegroundChangedCallback
                    }
                }
                if (notifyFg != null) {
                    // Refresh hub installation visibility when returning to foreground.
                    MyGoBridgeProtocol.invalidateHubInstalledCache()
                    runCatching { notifyFg?.invoke(true) }
                }
            }

            override fun onActivityStopped(activity: Activity) {
                var notifyBg: ((Boolean) -> Unit)? = null
                synchronized(stateLock) {
                    if (lifecycleCallbacks !== this) return
                    if (startedCount > 0) {
                        startedCount--
                    }
                    if (startedCount == 0) {
                        scheduleIdleUnbindLocked()
                        notifyBg = onForegroundChangedCallback
                    }
                }
                if (notifyBg != null) {
                    runCatching { notifyBg?.invoke(false) }
                }
            }
        }
        synchronized(stateLock) {
            attachedApp = app
            lifecycleCallbacks = callbacks
            onForegroundChangedCallback = onForegroundChanged
            autoIdleUnbindEnabled = autoIdleUnbind
            startedCount = if (initiallyForeground) 1 else 0
            idleSuspended = false
            scheduleIdleUnbindLocked()
        }
        app.registerActivityLifecycleCallbacks(callbacks)
    }

    /** Unregisters any previously attached ActivityLifecycleCallbacks and cancels idle timers. */
    fun detachLifecycle() {
        val prevApp: Application?
        val prevCallbacks: Application.ActivityLifecycleCallbacks?
        synchronized(stateLock) {
            cancelIdleUnbindLocked()
            prevApp = attachedApp
            prevCallbacks = lifecycleCallbacks
            attachedApp = null
            lifecycleCallbacks = null
            onForegroundChangedCallback = null
            autoIdleUnbindEnabled = false
            startedCount = 0
            idleSuspended = false
        }
        if (prevApp != null && prevCallbacks != null) {
            runCatching { prevApp.unregisterActivityLifecycleCallbacks(prevCallbacks) }
        }
    }

    /**
     * Controls whether BridgeService stays bound while no Activities are visible
     * when autoIdleUnbind is enabled. Defaults to false so standalone callers
     * automatically unbind after idleUnbindDelayMs.
     */
    fun setKeepAliveInBackground(keep: Boolean) {
        synchronized(stateLock) {
            keepAliveInBackground = keep
            if (keep) {
                idleSuspended = false
                cancelIdleUnbindLocked()
            } else {
                scheduleIdleUnbindLocked()
            }
        }
    }

    /** Clears idle-suspended state and cancels any pending Kotlin idle-unbind timer. */
    fun wake() {
        synchronized(stateLock) {
            idleSuspended = false
            cancelIdleUnbindLocked()
        }
    }

    /** Fast cached check reporting whether the signed official Easytier-MyGo hub is installed. */
    @JvmOverloads
    fun isHubInstalled(forceRefresh: Boolean = false): Boolean {
        return installedHint(forceRefresh)
    }

    /** Reports whether at least one attached Activity is currently started (foreground). */
    fun isForeground(): Boolean = synchronized(stateLock) { startedCount > 0 }

    /** Reports whether the client is currently idle-suspended in the background. */
    fun isIdleSuspended(): Boolean = synchronized(stateLock) { idleSuspended }

    /** Reports whether an active BridgeService Binder connection is currently held. */
    fun isBound(): Boolean = synchronized(stateLock) {
        val b = connection?.remote
        b != null && b.isBinderAlive
    }

    /**
     * Opens one fresh AF_UNIX socketpair FD connected to Easytier-MyGo's BridgeService.
     * Returns the detached native file descriptor (>= 0), or throws IOException when unavailable.
     *
     * When autoIdleUnbind is active and the client has already entered idleSuspended in the
     * background (startedCount == 0 && !keepAliveInBackground), unsolicited background
     * wake-binds are rejected unless wake() was called or allowBackgroundWake is true.
     * When Go's bridge.Manager owns lifecycle (autoIdleUnbind == false), Go's ActiveLeases
     * and EnsureAwake calls always dial cleanly without split-brain blocking.
     */
    @JvmOverloads
    @Throws(IOException::class)
    fun openBridgeFd(timeoutMs: Long = 3000L, allowBackgroundWake: Boolean = false): Int {
        val now = SystemClock.elapsedRealtime()
        if (timeoutMs <= 0L) throw SocketTimeoutException("Bridge deadline expired")
        val deadline = now + minOf(timeoutMs, Long.MAX_VALUE - now)
        val request = synchronized(stateLock) {
            if (autoIdleBackgroundLocked() && idleSuspended && !allowBackgroundWake) {
                throw IOException("MyGoBridgeClient is idle-suspended in background")
            }
            idleSuspended = false
            cancelIdleUnbindLocked()
            Open(generation, deadline).also { pending.add(it) }
        }
        try {
            opens.execute(request)
            if (!request.done.await(request.remaining(), TimeUnit.MILLISECONDS)) {
                throw SocketTimeoutException("Bridge deadline expired")
            }
            synchronized(stateLock) {
                request.failure?.let { throw it }
                request.checkActiveLocked()
                val binding = request.binding ?: throw IOException("Bridge canceled")
                if (binding.requireLiveLocked() !== request.remote) throw IOException("Binder replaced")
                // Only the waiting caller can detach. Cancellation always leaves a closeable PFD.
                val fd = checkNotNull(request.result).detachFd()
                request.result = null
                return fd
            }
        } catch (e: InterruptedException) {
            Thread.currentThread().interrupt()
            throw IOException("Bridge open interrupted", e)
        } catch (e: RejectedExecutionException) {
            throw IOException("Bridge busy", e)
        } finally {
            opens.remove(request)
            val abandoned = synchronized(stateLock) {
                pending.remove(request)
                if (request.epoch == generation) scheduleIdleUnbindLocked()
                // Do not wait for Android's unbind call on a caller's expired budget.
                if (request.done.count != 0L) request.binding?.let { detachLocked(it) } else null
            }
            if (abandoned != null) mainHandler.post { safeUnbind(abandoned) }
            runCatching { request.result?.close() }
        }
    }

    /** Owns the reply until the waiting caller claims it or abandons the request. */
    private inner class Open(val epoch: Long, val deadline: Long) : Runnable {
        val done = CountDownLatch(1)
        var binding: Binding? = null
        var remote: IBinder? = null
        var result: ParcelFileDescriptor? = null
        var failure: IOException? = null

        fun remaining(): Long = (deadline - SystemClock.elapsedRealtime()).also {
            if (it <= 0L) throw SocketTimeoutException("Bridge deadline expired")
        }

        fun checkActiveLocked() {
            if (epoch != generation || this !in pending) throw IOException("Bridge open canceled")
            remaining()
        }

        override fun run() {
            try {
                synchronized(stateLock) { checkActiveLocked() }
                if (!isHubInstalled()) throw IOException("Hub unavailable or unauthorized")
                val live = ensureBound(this)
                val service = synchronized(stateLock) {
                    binding = live
                    checkActiveLocked()
                    live.requireLiveLocked().also { remote = it }
                }
                val reply = transact(service)
                try {
                    synchronized(stateLock) {
                        checkActiveLocked()
                        if (live.requireLiveLocked() !== service) throw IOException("Binder replaced")
                        result = reply
                    }
                } catch (t: Throwable) {
                    reply.close()
                    throw t
                }
            } catch (t: Throwable) {
                synchronized(stateLock) { failure = t as? IOException ?: IOException("Bridge open failed", t) }
                binding?.let { release(it) }
            } finally {
                done.countDown()
            }
        }
    }

    /** Keeps parcels on the worker even when the synchronous transaction outlives its caller. */
    private fun transact(remote: IBinder): ParcelFileDescriptor {
        val data = Parcel.obtain()
        val reply = Parcel.obtain()
        try {
            data.writeInterfaceToken(MyGoBridgeProtocol.INTERFACE_DESCRIPTOR)
            if (!remote.transact(MyGoBridgeProtocol.TX_OPEN_SOCKETPAIR, data, reply, 0)) {
                throw IOException("BridgeService transact failed")
            }
            reply.readException()
            if (reply.readInt() == 0) {
                throw IOException("BridgeService returned no socketpair FD")
            }
            return ParcelFileDescriptor.CREATOR.createFromParcel(reply)
        } finally {
            data.recycle()
            reply.recycle()
        }
    }

    /** Cancels pending handoffs and unbinds. Already delivered FDs belong to the caller. */
    fun close() {
        val oldConn: ServiceConnection? = synchronized(stateLock) {
            cancelIdleUnbindLocked()
            cancelLocked()
        }
        safeUnbind(oldConn)
    }

    /** Only the attached Kotlin lifecycle may suspend an invisible client. */
    private fun autoIdleBackgroundLocked() =
        autoIdleUnbindEnabled && attachedApp != null && startedCount == 0 && !keepAliveInBackground

    /** Invalidate even a callback already dequeued and waiting for stateLock. */
    private fun cancelIdleUnbindLocked() {
        idleUnbindRunnable?.let { mainHandler.removeCallbacks(it) }
        idleUnbindRunnable = null
    }

    /** Start a full grace interval only when all current opens have finished. */
    private fun scheduleIdleUnbindLocked() {
        cancelIdleUnbindLocked()
        if (!autoIdleBackgroundLocked() || idleSuspended || pending.any { it.epoch == generation }) return
        val timer = object : Runnable {
            override fun run() {
                val old = synchronized(stateLock) {
                    if (idleUnbindRunnable !== this) return
                    idleUnbindRunnable = null
                    idleSuspended = true
                    cancelLocked()
                }
                safeUnbind(old)
            }
        }
        idleUnbindRunnable = timer
        mainHandler.postDelayed(timer, idleUnbindDelayMs.coerceAtLeast(0L))
    }

    /** One connection owns its latch, generation, and exactly one unbind obligation. */
    private inner class Binding(val epoch: Long, val installation: MyGoCertAllowlist.Installation) : ServiceConnection {
        val ready = CountDownLatch(1)
        var remote: IBinder? = null
        var bindReturned = false

        /** Rejects stale callbacks, replaced components and untrusted package updates. */
        override fun onServiceConnected(name: ComponentName?, service: IBinder?) {
            if (synchronized(stateLock) { connection !== this }) return
            if (name == null || name.packageName != MyGoBridgeProtocol.HUB_PACKAGE ||
                name.className != MyGoBridgeProtocol.HUB_SERVICE || service == null ||
                runCatching { verifyHub() }.getOrNull() != installation) {
                release(this)
                return
            }
            synchronized(stateLock) {
                if (connection !== this || epoch != generation) return
                remote = service
                ready.countDown()
            }
        }

        override fun onServiceDisconnected(name: ComponentName?) = release(this)
        override fun onBindingDied(name: ComponentName?) = release(this)
        override fun onNullBinding(name: ComponentName?) = release(this)

        /** Checks ownership at both transaction and detached descriptor handoffs. */
        fun requireLiveLocked(): IBinder {
            val service = remote
            if (epoch != generation || connection !== this || service == null || !service.isBinderAlive) {
                throw IOException("Bridge binding ended")
            }
            return service
        }
    }

    /** Cancels queued opens as well as the active connection under stateLock. */
    private fun cancelLocked(): Binding? {
        generation++
        pending.forEach { it.done.countDown() }
        return connection?.let { detachLocked(it) }
    }

    /** Retires only opens using this registration. Queued requests retain their own deadlines. */
    private fun detachLocked(old: Binding): Binding? {
        if (connection !== old) return null
        connection = null
        pending.forEach { if (it.binding === old) it.done.countDown() }
        old.ready.countDown()
        // During bindService the binding thread still owns the unbind obligation.
        return old.takeIf { it.bindReturned }
    }

    /** Releases only this registration, leaving a newer binding untouched. */
    private fun release(binding: Binding) {
        val old = synchronized(stateLock) {
            if (connection !== binding) return
            MyGoBridgeProtocol.invalidateHubInstalledCache()
            detachLocked(binding)
        }
        safeUnbind(old)
    }

    /** Serializes attempts without holding the lifecycle lock across platform calls. */
    private fun ensureBound(request: Open): Binding {
        val stale = synchronized(stateLock) {
            request.checkActiveLocked()
            val old = connection
            if (old != null && old.remote?.isBinderAlive == true) return old
            // Only the single worker registers connections.
            connection = null
            old
        }
        safeUnbind(stale)
        val installation = verifyHub() ?: throw IOException("Hub unavailable or unauthorized")
        val intent = Intent(MyGoBridgeProtocol.ACTION_BRIDGE).apply {
            setClassName(MyGoBridgeProtocol.HUB_PACKAGE, MyGoBridgeProtocol.HUB_SERVICE)
        }
        val binding = Binding(request.epoch, installation)
        synchronized(stateLock) {
            request.checkActiveLocked()
            request.binding = binding
            connection = binding
        }
        try {
            val bound = try {
                appContext.bindService(intent, binding, Context.BIND_AUTO_CREATE)
            } catch (e: RuntimeException) {
                throw IOException("Bridge bind failed", e)
            } finally {
                val canceled = synchronized(stateLock) {
                    binding.bindReturned = true
                    connection !== binding
                }
                if (canceled) safeUnbind(binding)
            }
            if (!bound) throw IOException("Bridge service unavailable")
            if (!binding.ready.await(request.remaining(), TimeUnit.MILLISECONDS)) {
                throw SocketTimeoutException("Bridge deadline expired")
            }
            synchronized(stateLock) {
                request.checkActiveLocked()
                binding.requireLiveLocked()
            }
            return binding
        } catch (e: InterruptedException) {
            Thread.currentThread().interrupt()
            throw IOException("Bridge bind interrupted", e)
        }
    }

    /** Android may require unbind even on an unsuccessful bind attempt. */
    private fun safeUnbind(conn: ServiceConnection?) {
        if (conn == null) return
        try {
            appContext.unbindService(conn)
        } catch (_: Throwable) {
        }
    }
}
