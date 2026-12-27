package dev.mygo

import android.content.Intent
import android.net.Uri
import android.os.Build
import android.provider.Settings
import androidx.core.content.FileProvider
import org.json.JSONObject
import java.io.File
import java.util.Locale

class ApkInstallerPlugin : MyGoPlugin {
    override fun call(method: String, args: JSONObject, reply: PluginReply) {
        val ctx = PluginHost.context
        when (method) {
            "canInstall" -> {
                val allowed = Build.VERSION.SDK_INT < 26 || ctx.packageManager.canRequestPackageInstalls()
                reply.success(JSONObject().put("allowed", allowed))
            }
            "openInstallSettings" -> {
                try {
                    val intent = Intent(
                        Settings.ACTION_MANAGE_UNKNOWN_APP_SOURCES,
                        Uri.parse("package:" + ctx.packageName)
                    ).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
                    (PluginHost.activity ?: ctx).startActivity(intent)
                    reply.success(null)
                } catch (e: Exception) {
                    reply.failure(PluginFailure("Failed", e.message ?: "failed to open install settings"))
                }
            }
            "install" -> {
                val rawPath = args.optString("path").trim()
                if (rawPath.isEmpty()) {
                    reply.failure(PluginFailure("InvalidArgument", "missing apk path"))
                    return
                }
                val canonicalFile = try {
                    File(rawPath).canonicalFile
                } catch (e: Exception) {
                    reply.failure(PluginFailure("InvalidArgument", e.message ?: "invalid apk path"))
                    return
                }
                if (!canonicalFile.exists() || !canonicalFile.isFile) {
                    reply.failure(PluginFailure("NotFound", "apk file not found"))
                    return
                }
                if (!canonicalFile.name.lowercase(Locale.ROOT).endsWith(".apk")) {
                    reply.failure(PluginFailure("InvalidArgument", "file must have .apk extension"))
                    return
                }
                val allowedRoots = try {
                    listOf(
                        File(ctx.cacheDir, "MewoSSH/updates").canonicalPath,
                        File(ctx.cacheDir, "updates").canonicalPath,
                        File(ctx.filesDir, "MewoSSH/updates").canonicalPath,
                        File(ctx.filesDir, "updates").canonicalPath
                    ).map { it.trimEnd(File.separatorChar) + File.separator }
                } catch (e: Exception) {
                    reply.failure(PluginFailure("Failed", e.message ?: "failed to resolve update directories"))
                    return
                }
                val canonicalPath = canonicalFile.path
                if (allowedRoots.none { canonicalPath.startsWith(it) }) {
                    reply.failure(PluginFailure("InvalidArgument", "apk path outside update directory"))
                    return
                }
                if (Build.VERSION.SDK_INT >= 26 && !ctx.packageManager.canRequestPackageInstalls()) {
                    try {
                        val settingsIntent = Intent(
                            Settings.ACTION_MANAGE_UNKNOWN_APP_SOURCES,
                            Uri.parse("package:" + ctx.packageName)
                        ).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
                        (PluginHost.activity ?: ctx).startActivity(settingsIntent)
                    } catch (_: Exception) {
                        // Ignore if no settings activity handles this intent.
                    }
                    reply.failure(PluginFailure("PermissionRequired", "请允许安装未知应用权限后继续"))
                    return
                }
                try {
                    val uri = FileProvider.getUriForFile(ctx, ctx.packageName + ".mygo.files", canonicalFile)
                    val intent = Intent(Intent.ACTION_VIEW)
                        .setDataAndType(uri, "application/vnd.android.package-archive")
                        .addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION or Intent.FLAG_ACTIVITY_NEW_TASK)
                    (PluginHost.activity ?: ctx).startActivity(intent)
                    reply.success(JSONObject().put("launched", true))
                } catch (e: Exception) {
                    reply.failure(PluginFailure("Failed", e.message ?: "failed to start apk installer"))
                }
            }
            else -> reply.failure(PluginFailure("NoMethod", method))
        }
    }
}
