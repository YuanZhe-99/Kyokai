package com.yuanzhe.kyokai

import android.content.Context
import android.content.pm.ApplicationInfo
import android.content.pm.PackageManager
import android.os.Build
import android.os.Process
import java.security.MessageDigest
import java.util.concurrent.CopyOnWriteArraySet

/**
 * Multi-keystore SHA-256 signing certificate allowlist verifying official sibling
 * MyGo Android APKs via PackageManager.GET_SIGNING_CERTIFICATES (inspecting only
 * active apkContentsSigners and requiring every active signer to match, plus
 * same-signer allowance for debug and unified-keystore builds).
 */
object MyGoCertAllowlist {
    /**
     * Verified official release APK active signing certificate SHA-256 hex
     * fingerprints (64-hex lowercase, matching PackageInfo.signingInfo.apkContentsSigners).
     */
    val DEFAULT_OFFICIAL_SHA256: Array<String> = arrayOf(
        "07101327f1d5b87c639513dd024c6366be66c2a04b0c5a6355ef1b09de141b5c",
        "596f6d72efceaf4135bfe6e0d4ba16a8eff17a929a1a06675499f8f8a6b25877",
        "7c498e2b8c45aa367c3d28c2f1532a6ce64f1e69a309bb3924b99e926c8a1fea",
        "aec4c7e2bf1f7668775608bbfbc671d72da4e3b222d5bd55af6a6197d13e4c81",
    )

    private val pinnedSha256 = CopyOnWriteArraySet<String>()

    init {
        registerOfficialFingerprints(*DEFAULT_OFFICIAL_SHA256)
    }

    /** Registers official release signing certificate SHA-256 hex fingerprints. */
    fun registerOfficialFingerprints(vararg sha256Hex: String) {
        for (raw in sha256Hex) {
            normalizeSha256(raw)?.let { pinnedSha256.add(it) }
        }
    }

    /** Normalizes a bare or colon-delimited 64-hex SHA-256 fingerprint to lowercase. */
    fun normalizeSha256(raw: String): String? {
        val clean = raw.trim().replace(":", "").lowercase()
        if (clean.length != 64) return null
        for (ch in clean) {
            val ok = (ch in '0'..'9') || (ch in 'a'..'f')
            if (!ok) return null
        }
        return clean
    }

    /**
     * Verifies whether callingUid belongs to an authorized official MyGo sibling APK.
     * Returns the authorized package name, or null when verification fails (fail-closed).
     */
    fun verifyCallingUid(context: Context, callingUid: Int): String? {
        if (callingUid <= 0) return null
        if (callingUid == Process.myUid()) return context.packageName

        val pm = context.packageManager
        val pkgs = pm.getPackagesForUid(callingUid) ?: return null
        val selfCerts = readActiveCertSha256Set(pm, context.packageName)
        val allowSameSigner = isDebuggable(context) || selfCerts.isNotEmpty()

        for (pkg in pkgs) {
            if (verifyPackage(pm, pkg, selfCerts, allowSameSigner)) {
                return pkg
            }
        }
        return null
    }

    /** Verifies whether targetPkg is signed exclusively by allowlisted official certificates (or same signer). */
    fun verifyPackage(context: Context, targetPkg: String): Boolean {
        val pm = context.packageManager
        val selfCerts = readActiveCertSha256Set(pm, context.packageName)
        val allowSameSigner = isDebuggable(context) || selfCerts.isNotEmpty()
        return verifyPackage(pm, targetPkg, selfCerts, allowSameSigner)
    }

    private fun verifyPackage(
        pm: PackageManager,
        pkg: String,
        selfCerts: Set<String>,
        allowSameSigner: Boolean,
    ): Boolean {
        val callerCerts = readActiveCertSha256Set(pm, pkg)
        if (callerCerts.isEmpty()) return false
        return callerCerts.all { fp ->
            pinnedSha256.contains(fp) || (allowSameSigner && selfCerts.contains(fp))
        }
    }

    private fun isDebuggable(context: Context): Boolean {
        return (context.applicationInfo.flags and ApplicationInfo.FLAG_DEBUGGABLE) != 0
    }

    @Suppress("DEPRECATION")
    fun readActiveCertSha256Set(pm: PackageManager, packageName: String): Set<String> {
        return try {
            val rawCerts = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P) {
                val info = pm.getPackageInfo(packageName, PackageManager.GET_SIGNING_CERTIFICATES)
                val si = info.signingInfo ?: return emptySet()
                // Always inspect active apkContentsSigners; never accept rotated-away signingCertificateHistory.
                si.apkContentsSigners?.map { it.toByteArray() }.orEmpty()
            } else {
                val info = pm.getPackageInfo(packageName, PackageManager.GET_SIGNATURES)
                info.signatures?.map { it.toByteArray() }.orEmpty()
            }
            val md = MessageDigest.getInstance("SHA-256")
            rawCerts.map { bytes ->
                md.digest(bytes).joinToString("") { "%02x".format(it) }
            }.toSet()
        } catch (_: Throwable) {
            emptySet()
        }
    }
}
