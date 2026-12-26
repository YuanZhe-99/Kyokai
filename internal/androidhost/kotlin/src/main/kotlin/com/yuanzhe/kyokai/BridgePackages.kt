package com.yuanzhe.kyokai

import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.content.IntentFilter
import android.os.Build

/** Invalidates package state without binding or querying providers in the background. */
internal fun MyGoBridgeClient.watchBridgePackages(context: Context): AutoCloseable {
    val app = context.applicationContext
    val receiver = object : BroadcastReceiver() {
        override fun onReceive(context: Context, intent: Intent) {
            if (intent.action != Intent.ACTION_PACKAGE_REPLACED &&
                intent.getBooleanExtra(Intent.EXTRA_REPLACING, false)) return
            if (intent.data?.schemeSpecificPart == MyGoBridgeProtocol.HUB_PACKAGE) {
                MyGoBridgeProtocol.invalidateHubInstalledCache()
                this@watchBridgePackages.close()
            }
            MyGoIdentityConsensus.invalidateCache()
        }
    }
    val filter = IntentFilter().apply {
        addAction(Intent.ACTION_PACKAGE_ADDED)
        addAction(Intent.ACTION_PACKAGE_REMOVED)
        addAction(Intent.ACTION_PACKAGE_REPLACED)
        addDataScheme("package")
    }
    if (Build.VERSION.SDK_INT >= 33) {
        app.registerReceiver(receiver, filter, Context.RECEIVER_NOT_EXPORTED)
    } else {
        app.registerReceiver(receiver, filter)
    }
    MyGoBridgeProtocol.invalidateHubInstalledCache()
    return AutoCloseable { app.unregisterReceiver(receiver) }
}
