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
import java.util.concurrent.CountDownLatch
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

    /**
     * Fast cached check reporting whether the signed official Easytier-MyGo hub
     * package is installed without calling bindService(BIND_AUTO_CREATE).
     */
    @JvmOverloads
    fun isHubInstalled(context: Context, forceRefresh: Boolean = false): Boolean {
        val now = SystemClock.elapsedRealtime()
        synchronized(installCacheLock) {
            if (!forceRefresh && hasCachedInstalled) {
                val ttl = if (cachedInstalled) HUB_INSTALLED_POSITIVE_TTL_MS else HUB_INSTALLED_NEGATIVE_TTL_MS
                val age = now - cachedInstalledAtMs
                if (age in 0L until ttl) {
                    return cachedInstalled
                }
            }
        }
        val installed = MyGoCertAllowlist.verifyPackage(context.applicationContext ?: context, HUB_PACKAGE)
        synchronized(installCacheLock) {
            cachedInstalled = installed
            cachedInstalledAtMs = SystemClock.elapsedRealtime()
            hasCachedInstalled = true
        }
        return installed
    }

    /** Clears the cached hub installation status (e.g. when returning to foreground). */
    fun invalidateHubInstalledCache() {
        synchronized(installCacheLock) {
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
        if (reply == null) {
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
 * on demand and acquires detached AF_UNIX socketpair FDs for Go's bridge dialer.
 */
class MyGoBridgeClient @JvmOverloads constructor(
    context: Context,
    private val idleUnbindDelayMs: Long = MyGoBridgeProtocol.DEFAULT_IDLE_UNBIND_DELAY_MS,
) {
    private val appContext: Context = context.applicationContext ?: context
    private val mainHandler = Handler(Looper.getMainLooper())
    private val stateLock = Any()
    private val bindLock = Any()

    private var binder: IBinder? = null
    private var connection: ServiceConnection? = null

    private var attachedApp: Application? = null
    private var lifecycleCallbacks: Application.ActivityLifecycleCallbacks? = null
    private var onForegroundChangedCallback: ((Boolean) -> Unit)? = null
    private var autoIdleUnbindEnabled: Boolean = false
    private var startedCount: Int = 0
    private var keepAliveInBackground: Boolean = false
    private var idleSuspended: Boolean = false

    private val idleUnbindRunnable = Runnable {
        val shouldClose = synchronized(stateLock) {
            if (autoIdleUnbindEnabled && attachedApp != null && startedCount == 0 && !keepAliveInBackground) {
                idleSuspended = true
                true
            } else {
                false
            }
        }
        if (shouldClose) {
            close()
        }
    }

    /**
     * Attaches ActivityLifecycleCallbacks to track foreground visibility (startedCount > 0)
     * and notify onForegroundChanged on foreground/background transitions.
     *
     * When onForegroundChanged is provided (wiring to Go's bridge.Manager.SetForeground),
     * autoIdleUnbind defaults to false so Go's bridge.Manager owns IdleGrace, ActiveLeases,
     * BackgroundPolicy, and EnsureAwake and calls close() via OnIdleSuspend only when truly idle.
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
                    val wasVisible = startedCount > 0
                    startedCount++
                    if (!wasVisible) {
                        idleSuspended = false
                        mainHandler.removeCallbacks(idleUnbindRunnable)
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
                    if (startedCount > 0) {
                        startedCount--
                    }
                    if (startedCount == 0) {
                        if (autoIdleUnbindEnabled && !keepAliveInBackground) {
                            scheduleIdleUnbindLocked()
                        }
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
        }
        app.registerActivityLifecycleCallbacks(callbacks)
    }

    /** Unregisters any previously attached ActivityLifecycleCallbacks and cancels idle timers. */
    fun detachLifecycle() {
        val prevApp: Application?
        val prevCallbacks: Application.ActivityLifecycleCallbacks?
        synchronized(stateLock) {
            mainHandler.removeCallbacks(idleUnbindRunnable)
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
     * when autoIdleUnbind is enabled.
     */
    fun setKeepAliveInBackground(keep: Boolean) {
        synchronized(stateLock) {
            keepAliveInBackground = keep
            if (keep) {
                idleSuspended = false
                mainHandler.removeCallbacks(idleUnbindRunnable)
            } else if (autoIdleUnbindEnabled && attachedApp != null && startedCount == 0) {
                scheduleIdleUnbindLocked()
            }
        }
    }

    /** Clears idle-suspended state and cancels any pending Kotlin idle-unbind timer. */
    fun wake() {
        synchronized(stateLock) {
            idleSuspended = false
            mainHandler.removeCallbacks(idleUnbindRunnable)
        }
    }

    /** Fast cached check reporting whether the signed official Easytier-MyGo hub is installed. */
    @JvmOverloads
    fun isHubInstalled(forceRefresh: Boolean = false): Boolean {
        return MyGoBridgeProtocol.isHubInstalled(appContext, forceRefresh)
    }

    /** Reports whether at least one attached Activity is currently started (foreground). */
    fun isForeground(): Boolean = synchronized(stateLock) { startedCount > 0 }

    /** Reports whether the client is currently idle-suspended in the background. */
    fun isIdleSuspended(): Boolean = synchronized(stateLock) { idleSuspended }

    /** Reports whether an active BridgeService Binder connection is currently held. */
    fun isBound(): Boolean = synchronized(stateLock) {
        val b = binder
        b != null && b.isBinderAlive
    }

    /**
     * Opens one fresh AF_UNIX socketpair FD connected to Easytier-MyGo's BridgeService.
     * Returns the detached native file descriptor (>= 0), or throws IOException when unavailable.
     */
    @JvmOverloads
    @Throws(IOException::class)
    fun openBridgeFd(timeoutMs: Long = 3000L, allowBackgroundWake: Boolean = false): Int {
        if (!isHubInstalled()) {
            throw IOException("Easytier-MyGo hub package not installed or unauthorized")
        }
        synchronized(stateLock) {
            val isAutoIdleBg = autoIdleUnbindEnabled && attachedApp != null && startedCount == 0 && !keepAliveInBackground
            if (isAutoIdleBg && idleSuspended && !allowBackgroundWake) {
                throw IOException("MyGoBridgeClient is idle-suspended in background")
            }
            if (allowBackgroundWake && isAutoIdleBg) {
                idleSuspended = false
                scheduleIdleUnbindLocked()
            }
        }

        val remote = ensureBound(timeoutMs)
            ?: throw IOException("Easytier-MyGo BridgeService unavailable")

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
            val pfd = ParcelFileDescriptor.CREATOR.createFromParcel(reply)
            return pfd.detachFd()
        } catch (t: Throwable) {
            if (t is IOException) throw t
            throw IOException("openBridgeFd failed: ${t.message}", t)
        } finally {
            data.recycle()
            reply.recycle()
        }
    }

    /** Unbinds any active ServiceConnection to Easytier-MyGo immediately. */
    fun close() {
        val oldConn: ServiceConnection? = synchronized(stateLock) {
            mainHandler.removeCallbacks(idleUnbindRunnable)
            val prev = connection
            connection = null
            binder = null
            prev
        }
        safeUnbind(oldConn)
    }

    private fun scheduleIdleUnbindLocked() {
        mainHandler.removeCallbacks(idleUnbindRunnable)
        val delay = if (idleUnbindDelayMs > 0L) idleUnbindDelayMs else 0L
        mainHandler.postDelayed(idleUnbindRunnable, delay)
    }

    private fun ensureBound(timeoutMs: Long): IBinder? {
        synchronized(stateLock) {
            val existing = binder
            if (existing != null && existing.isBinderAlive) {
                return existing
            }
        }
        // Serialize rebind attempts so concurrent callers never leak parallel ServiceConnections.
        synchronized(bindLock) {
            synchronized(stateLock) {
                val existing = binder
                if (existing != null && existing.isBinderAlive) {
                    return existing
                }
            }
            // Always unbind any stale prior ServiceConnection before creating a new one.
            val staleConn: ServiceConnection? = synchronized(stateLock) {
                val prev = connection
                connection = null
                binder = null
                prev
            }
            safeUnbind(staleConn)

            val latch = CountDownLatch(1)
            lateinit var conn: ServiceConnection
            conn = object : ServiceConnection {
                override fun onServiceConnected(name: ComponentName?, service: IBinder?) {
                    synchronized(stateLock) {
                        if (connection === conn) {
                            binder = service
                        }
                    }
                    latch.countDown()
                }

                override fun onServiceDisconnected(name: ComponentName?) {
                    synchronized(stateLock) {
                        if (connection === conn) {
                            binder = null
                        }
                    }
                }

                override fun onBindingDied(name: ComponentName?) {
                    val dead: ServiceConnection? = synchronized(stateLock) {
                        if (connection === conn) {
                            connection = null
                            binder = null
                            conn
                        } else {
                            null
                        }
                    }
                    safeUnbind(dead)
                }
            }

            synchronized(stateLock) {
                connection = conn
            }
            val intent = Intent(MyGoBridgeProtocol.ACTION_BRIDGE).apply {
                setClassName(MyGoBridgeProtocol.HUB_PACKAGE, MyGoBridgeProtocol.HUB_SERVICE)
            }
            val ok = try {
                appContext.bindService(intent, conn, Context.BIND_AUTO_CREATE)
            } catch (_: Throwable) {
                false
            }
            if (!ok) {
                synchronized(stateLock) {
                    if (connection === conn) {
                        connection = null
                        binder = null
                    }
                }
                safeUnbind(conn)
                return null
            }

            latch.await(timeoutMs, TimeUnit.MILLISECONDS)
            val resolved = synchronized(stateLock) {
                val b = binder
                if (b != null && b.isBinderAlive) {
                    b
                } else {
                    if (connection === conn) {
                        connection = null
                        binder = null
                    }
                    null
                }
            }
            if (resolved == null) {
                safeUnbind(conn)
            }
            return resolved
        }
    }

    private fun safeUnbind(conn: ServiceConnection?) {
        if (conn == null) return
        try {
            appContext.unbindService(conn)
        } catch (_: Throwable) {
        }
    }
}
