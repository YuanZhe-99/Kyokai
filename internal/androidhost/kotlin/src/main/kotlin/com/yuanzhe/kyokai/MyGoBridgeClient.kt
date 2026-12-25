package com.yuanzhe.kyokai

import android.content.ComponentName
import android.content.Context
import android.content.Intent
import android.content.ServiceConnection
import android.os.IBinder
import android.os.Parcel
import android.os.ParcelFileDescriptor
import java.io.IOException
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit

/** Wire constants matching EasyTier MyGo's exported BridgeService. */
object MyGoBridgeProtocol {
    const val ACTION_BRIDGE = "com.yuanzhe.easytiermygo.action.MYGO_NETBRIDGE"
    const val HUB_PACKAGE = "com.yuanzhe.easytiermygo"
    const val HUB_SERVICE = "com.yuanzhe.easytiermygo.BridgeService"
    const val INTERFACE_DESCRIPTOR = "com.yuanzhe.easytiermygo.IMyGoNetBridge"
    const val TX_OPEN_SOCKETPAIR = IBinder.FIRST_CALL_TRANSACTION
}

/**
 * Binder client connecting Kyokai on Android to EasyTier MyGo's exported
 * BridgeService using BIND_AUTO_CREATE and AF_UNIX Os.socketpair FDs
 * (zero localhost TCP ports exposed).
 */
class MyGoBridgeClient(private val context: Context) {
    private val stateLock = Any()
    private val bindLock = Any()
    private var binder: IBinder? = null
    private var connection: ServiceConnection? = null

    /**
     * Opens one fresh AF_UNIX socketpair FD connected to EasyTier MyGo's BridgeService.
     * Returns the detached native file descriptor (>= 0), or throws IOException when unavailable.
     */
    @Throws(IOException::class)
    fun openBridgeFd(timeoutMs: Long = 3000L): Int {
        if (!MyGoCertAllowlist.verifyPackage(context, MyGoBridgeProtocol.HUB_PACKAGE)) {
            throw IOException("EasyTier MyGo package not installed or unauthorized")
        }
        val remote = ensureBound(timeoutMs)
            ?: throw IOException("EasyTier MyGo BridgeService unavailable")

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

    /** Unbinds any active ServiceConnection to EasyTier MyGo. */
    fun close() {
        val oldConn: ServiceConnection? = synchronized(stateLock) {
            val prev = connection
            connection = null
            binder = null
            prev
        }
        safeUnbind(oldConn)
    }

    private fun ensureBound(timeoutMs: Long): IBinder? {
        synchronized(stateLock) {
            val existing = binder
            if (existing != null && existing.isBinderAlive) {
                return existing
            }
        }
        synchronized(bindLock) {
            synchronized(stateLock) {
                val existing = binder
                if (existing != null && existing.isBinderAlive) {
                    return existing
                }
            }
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
                context.bindService(intent, conn, Context.BIND_AUTO_CREATE)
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
            context.unbindService(conn)
        } catch (_: Throwable) {
        }
    }
}
