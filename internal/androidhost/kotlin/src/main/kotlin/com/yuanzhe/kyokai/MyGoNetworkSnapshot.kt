package com.yuanzhe.kyokai

import android.content.Context
import android.net.ConnectivityManager
import android.net.NetworkCapabilities
import java.net.NetworkInterface
import org.json.JSONArray
import org.json.JSONObject

/**
 * Android 11+ (targetSdk 36) interface snapshot helper using ConnectivityManager
 * so Go's netaddr package receives accurate Wi-Fi/Cellular/VPN interface prefixes
 * where direct NETLINK_ROUTE enumeration is restricted.
 */
object MyGoNetworkSnapshot {
    /**
     * Collects all active OS network links and serializes them as a JSON array
     * matching Go's []androidbridge.LinkSnapshot schema.
     */
    @Suppress("DEPRECATION")
    fun snapshotJson(context: Context): String {
        val cm = context.getSystemService(Context.CONNECTIVITY_SERVICE) as? ConnectivityManager
            ?: return "[]"
        val arr = JSONArray()
        for (net in cm.allNetworks) {
            val lp = cm.getLinkProperties(net) ?: continue
            val caps = cm.getNetworkCapabilities(net)
            val ifName = lp.interfaceName?.trim().orEmpty()
            if (ifName.isEmpty()) continue

            val isVpn = caps?.hasTransport(NetworkCapabilities.TRANSPORT_VPN) == true
            val isCellular = caps?.hasTransport(NetworkCapabilities.TRANSPORT_CELLULAR) == true ||
                isCellularInterfaceName(ifName)
            val isWifiOrEth = caps?.hasTransport(NetworkCapabilities.TRANSPORT_WIFI) == true ||
                caps?.hasTransport(NetworkCapabilities.TRANSPORT_ETHERNET) == true

            val cidrs = JSONArray()
            for (la in lp.linkAddresses) {
                val host = la.address?.hostAddress ?: continue
                val cleanHost = host.substringBefore('%')
                cidrs.put("$cleanHost/${la.prefixLength}")
            }

            arr.put(
                JSONObject()
                    .put("name", ifName)
                    .put("index", runCatching { NetworkInterface.getByName(ifName)?.index }.getOrNull() ?: 0)
                    .put("up", true)
                    .put("loopback", ifName == "lo")
                    .put("point_to_point", isVpn || (ifName.startsWith("tun") && !isCellular))
                    .put("has_hw_addr", isWifiOrEth && !isVpn && !isCellular)
                    .put("cellular", isCellular)
                    .put("cidrs", cidrs),
            )
        }
        return arr.toString()
    }

    private fun isCellularInterfaceName(ifName: String): Boolean {
        val lower = ifName.lowercase()
        return lower.startsWith("rmnet") ||
            lower.startsWith("v4-rmnet") ||
            lower.startsWith("ccmni") ||
            lower.startsWith("pdp_ip") ||
            lower.startsWith("clat") ||
            lower.startsWith("wwan")
    }
}
