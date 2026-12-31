package com.meowwatch.app;

import android.app.Activity;
import android.app.UiModeManager;
import android.app.PictureInPictureParams;
import android.content.ContentProvider;
import android.content.ContentValues;
import android.content.pm.ActivityInfo;
import android.content.Intent;
import android.content.pm.PackageInfo;
import android.content.pm.PackageManager;
import android.database.Cursor;
import android.database.MatrixCursor;
import android.os.ParcelFileDescriptor;
import android.provider.OpenableColumns;
import android.provider.Settings;
import android.content.res.Configuration;
import android.graphics.Color;
import android.os.Build;
import android.net.Uri;
import android.os.Bundle;
import android.util.DisplayMetrics;
import android.util.Rational;
import android.view.View;
import android.view.ViewGroup;
import android.view.Window;
import android.view.WindowInsets;
import android.view.WindowInsetsController;
import android.view.WindowManager;
import android.graphics.Rect;
import android.webkit.JavascriptInterface;
import android.webkit.WebResourceRequest;
import android.webkit.WebSettings;
import android.webkit.WebView;
import android.webkit.WebViewClient;
import android.widget.TextView;

import mobile.Mobile;

/**
 * Minimal shell: start the embedded Go backend, load its loopback
 * URL in a full-screen WebView. All UI lives in the web frontend.
 *
 * The shell owns the three things a WebView cannot do itself:
 * landscape immersive fullscreen, native picture-in-picture, and
 * back-button layering (exit fullscreen before leaving the page).
 * The frontend reaches them through the MeowWatchAndroid bridge.
 */
public class MainActivity extends Activity {

    private static final int REQ_EXPORT_BACKUP = 4101;
    private static final int REQ_IMPORT_BACKUP = 4102;

    private WebView webView;
    private boolean isTv; // TV package or TV UI mode: platform=tv, no PiP
    private boolean fullscreen;
    private boolean keepAwake; // portrait playback keep-screen-on (bridge)
    private String backendUrl; // loopback origin, for backup bridge HTTP

    /** JS bridge: window.MeowWatchAndroid.* (see web/app.js). */
    public class Bridge {
        @JavascriptInterface
        public void setFullscreen(boolean on) {
            runOnUiThread(() -> applyFullscreen(on));
        }

        /** Portrait playback must not let the screen sleep either;
         *  page calls this on playing/pause/ended. Fullscreen holds
         *  its own keep-on, either one wins. */
        @JavascriptInterface
        public void setKeepScreenOn(boolean on) {
            runOnUiThread(() -> {
                keepAwake = on;
                updateKeepScreenOn();
            });
        }

        /**
         * Native PiP. The page passes the video's intrinsic size and its
         * on-screen rect (CSS px, scaled by devicePixelRatio in JS).
         * Window size itself is system-controlled — double-tap size
         * steps and pinch resize belong to the OS/OEM (OriginOS), no
         * public API lets the app dictate them. What the app CAN do:
         * give the true aspect ratio (so a large window is usable
         * picture, not letterbox), the source rect hint (smooth morph
         * from the inline video), auto-enter on home (API 31+) and
         * seamless resize (API 31+, so pinch/double-tap resizing
         * doesn't restart rendering).
         */
        @JavascriptInterface
        public boolean enterPip(int videoW, int videoH,
                                int left, int top, int right, int bottom) {
            if (isTv) return false; // TV 版没有画中画
            if (Build.VERSION.SDK_INT < Build.VERSION_CODES.O
                    || !getPackageManager().hasSystemFeature(
                            PackageManager.FEATURE_PICTURE_IN_PICTURE)) {
                return false;
            }
            runOnUiThread(() -> {
                try {
                    PictureInPictureParams.Builder b =
                            new PictureInPictureParams.Builder()
                                    .setAspectRatio(clampAspect(videoW, videoH));
                    if (right > left && bottom > top) {
                        b.setSourceRectHint(new Rect(left, top, right, bottom));
                    }
                    if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
                        b.setAutoEnterEnabled(true);
                        b.setSeamlessResizeEnabled(true);
                    }
                    enterPictureInPictureMode(b.build());
                } catch (Exception ignored) {
                    // PiP refused (OEM policy etc.) — page keeps playing inline.
                }
            });
            return true;
        }

        /** Legacy no-arg entry (older cached page): 16:9 default. */
        @JavascriptInterface
        public boolean enterPip() {
            return enterPip(16, 9, 0, 0, 0, 0);
        }

        /** Config backup export: system file picker (SAF), user picks
         *  the location in the file manager. Result returns through
         *  window.meowBackupResult(ok, message). */
        @JavascriptInterface
        public void exportConfig() {
            runOnUiThread(() -> {
                Intent intent = new Intent(Intent.ACTION_CREATE_DOCUMENT);
                intent.addCategory(Intent.CATEGORY_OPENABLE);
                intent.setType("application/zip");
                String stamp = new java.text.SimpleDateFormat("yyyyMMdd",
                        java.util.Locale.US).format(new java.util.Date());
                intent.putExtra(Intent.EXTRA_TITLE,
                        "meowwatch-backup-" + stamp + ".zip");
                try {
                    startActivityForResult(intent, REQ_EXPORT_BACKUP);
                } catch (Exception e) {
                    backupResult(false, "打不开文件选择器");
                }
            });
        }

        /** Config backup import: user picks a previously exported zip. */
        @JavascriptInterface
        public void importConfig() {
            runOnUiThread(() -> {
                Intent intent = new Intent(Intent.ACTION_OPEN_DOCUMENT);
                intent.addCategory(Intent.CATEGORY_OPENABLE);
                intent.setType("*/*");
                try {
                    startActivityForResult(intent, REQ_IMPORT_BACKUP);
                } catch (Exception e) {
                    backupResult(false, "打不开文件选择器");
                }
            });
        }

        @JavascriptInterface
        public boolean pipSupported() {
            return !isTv && Build.VERSION.SDK_INT >= Build.VERSION_CODES.O
                    && getPackageManager().hasSystemFeature(
                            PackageManager.FEATURE_PICTURE_IN_PICTURE);
        }

        // --- online update (v1.1, phone only; TV stays U-disk) ---
        // The page compares version.json's android.versionCode
        // against appVersionCode(), downloads the APK through the
        // Go backend, then calls installUpdate(). Every entry point
        // refuses on TV.

        @JavascriptInterface
        public String appVersionName() {
            try {
                PackageInfo info = getPackageManager()
                        .getPackageInfo(getPackageName(), 0);
                return info.versionName == null ? "" : info.versionName;
            } catch (Exception e) {
                return "";
            }
        }

        @JavascriptInterface
        public int appVersionCode() {
            try {
                PackageInfo info = getPackageManager()
                        .getPackageInfo(getPackageName(), 0);
                long code = Build.VERSION.SDK_INT >= Build.VERSION_CODES.P
                        ? info.getLongVersionCode() : info.versionCode;
                return (int) code;
            } catch (Exception e) {
                return 0;
            }
        }

        /** Whether the system will let us hand an APK to the
         *  installer (the per-app "install unknown apps" switch). */
        @JavascriptInterface
        public boolean canInstallPackages() {
            if (isTv) return false;
            if (Build.VERSION.SDK_INT < Build.VERSION_CODES.O) return true;
            return getPackageManager().canRequestPackageInstalls();
        }

        /** Opens the system settings page for that switch. The user
         *  flips it and comes back; the page re-checks on the next
         *  installUpdate() tap — we never loop them ourselves. */
        @JavascriptInterface
        public void openInstallPermissionSettings() {
            if (isTv) return;
            runOnUiThread(() -> {
                try {
                    Intent intent = new Intent(
                            Settings.ACTION_MANAGE_UNKNOWN_APP_SOURCES,
                            Uri.parse("package:" + getPackageName()));
                    startActivity(intent);
                } catch (Exception ignored) {
                    // Some OEM ROMs hide the page; the page's toast
                    // already tells the user where to look manually.
                }
            });
        }

        /**
         * Hands the backend-downloaded APK to the system installer
         * for a signature-checked overlay install. Result returns
         * through window.meowUpdateResult(ok, message):
         * "need-permission" when the unknown-sources switch is off
         * (page guides the user), "installing" once the installer
         * is on screen (the system owns the rest — including
         * refusing a signature mismatch, which is exactly the
         * protection we want).
         */
        @JavascriptInterface
        public void installUpdate() {
            if (isTv) {
                updateResult(false, "电视版请用 U 盘更新");
                return;
            }
            new Thread(() -> {
                try {
                    if (backendUrl == null) {
                        updateResult(false, "后端还没准备好，再试一次吧");
                        return;
                    }
                    String resp = httpPost(backendUrl
                            + "/api/update/android/apply", new byte[0]);
                    if (!resp.contains("\"ok\"")) {
                        updateResult(false, extractError(resp));
                        return;
                    }
                    java.io.File apk = new java.io.File(
                            new java.io.File(getFilesDir(), "update"),
                            UPDATE_APK_NAME);
                    if (!apk.isFile() || apk.length() == 0) {
                        updateResult(false, "更新包不见了，请重新下载");
                        return;
                    }
                    if (!canInstallPackages()) {
                        updateResult(false, "need-permission");
                        return;
                    }
                    Uri uri = new Uri.Builder()
                            .scheme("content")
                            .authority(getPackageName() + ".updateprovider")
                            .appendPath(UPDATE_APK_NAME)
                            .build();
                    Intent intent = new Intent(Intent.ACTION_VIEW);
                    intent.setDataAndType(uri,
                            "application/vnd.android.package-archive");
                    intent.addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION
                            | Intent.FLAG_ACTIVITY_NEW_TASK);
                    runOnUiThread(() -> {
                        try {
                            startActivity(intent);
                            updateResult(true, "installing");
                        } catch (Exception e) {
                            updateResult(false, "打不开系统安装器");
                        }
                    });
                } catch (Exception e) {
                    updateResult(false, "安装没启动起来，再试一次吧");
                }
            }, "meowwatch-update").start();
        }
    }

    /** Must match androidAPKName in internal/app/update.go. */
    static final String UPDATE_APK_NAME = "MeowWatch-update.apk";

    private void updateResult(boolean ok, String message) {
        String js = "window.meowUpdateResult && window.meowUpdateResult("
                + ok + "," + org.json.JSONObject.quote(message) + ")";
        runOnUiThread(() -> {
            if (webView != null) webView.evaluateJavascript(js, null);
        });
    }

    /**
     * Serves exactly one file — the staged update APK — to the
     * system installer. Hand-written instead of androidx
     * FileProvider (this shell has no androidx). Declared only in
     * the phone manifest; the TV manifest has no provider and no
     * REQUEST_INSTALL_PACKAGES permission. Any other path, and any
     * write attempt, is refused: this is not a general file server.
     */
    public static class UpdateProvider extends ContentProvider {
        private java.io.File apkFile() {
            return new java.io.File(
                    new java.io.File(getContext().getFilesDir(), "update"),
                    UPDATE_APK_NAME);
        }

        private boolean isApkUri(Uri uri) {
            java.util.List<String> seg = uri.getPathSegments();
            return seg.size() == 1 && UPDATE_APK_NAME.equals(seg.get(0));
        }

        @Override
        public boolean onCreate() {
            return true;
        }

        @Override
        public ParcelFileDescriptor openFile(Uri uri, String mode)
                throws java.io.FileNotFoundException {
            if (!isApkUri(uri) || !"r".equals(mode)) {
                throw new java.io.FileNotFoundException("not available");
            }
            return ParcelFileDescriptor.open(apkFile(),
                    ParcelFileDescriptor.MODE_READ_ONLY);
        }

        @Override
        public String getType(Uri uri) {
            return isApkUri(uri)
                    ? "application/vnd.android.package-archive" : null;
        }

        @Override
        public Cursor query(Uri uri, String[] projection, String sel,
                            String[] selArgs, String sort) {
            if (!isApkUri(uri)) return null;
            MatrixCursor cursor = new MatrixCursor(new String[]{
                    OpenableColumns.DISPLAY_NAME, OpenableColumns.SIZE});
            java.io.File f = apkFile();
            cursor.addRow(new Object[]{UPDATE_APK_NAME, f.length()});
            return cursor;
        }

        @Override
        public Uri insert(Uri uri, ContentValues values) {
            throw new UnsupportedOperationException();
        }

        @Override
        public int update(Uri uri, ContentValues values, String sel,
                          String[] selArgs) {
            throw new UnsupportedOperationException();
        }

        @Override
        public int delete(Uri uri, String sel, String[] selArgs) {
            throw new UnsupportedOperationException();
        }
    }

    @Override
    protected void onCreate(Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);

        // TV variant is its own package (com.meowwatch.tv); a phone
        // package sideloaded on a box also counts via UI mode.
        UiModeManager uiMode = (UiModeManager) getSystemService(UI_MODE_SERVICE);
        isTv = getPackageName().endsWith(".tv")
                || (uiMode != null && uiMode.getCurrentModeType()
                        == Configuration.UI_MODE_TYPE_TELEVISION);
        if (isTv) {
            setRequestedOrientation(
                    ActivityInfo.SCREEN_ORIENTATION_SENSOR_LANDSCAPE);
        }

        webView = new WebView(this);
        webView.setBackgroundColor(Color.rgb(16, 16, 20));
        webView.setLayoutParams(new ViewGroup.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.MATCH_PARENT));

        WebSettings settings = webView.getSettings();
        settings.setJavaScriptEnabled(true);
        settings.setDomStorageEnabled(true);
        settings.setMediaPlaybackRequiresUserGesture(false);
        // Page is http://127.0.0.1 but posters/streams are https;
        // allow the mix so remote images load.
        settings.setMixedContentMode(WebSettings.MIXED_CONTENT_ALWAYS_ALLOW);
        settings.setLoadWithOverviewMode(true);
        settings.setUseWideViewPort(true);

        webView.setNestedScrollingEnabled(true);
        // Phone: no WebView long-press menu. Long-pressing the video
        // then sliding is the swipe-seek gesture; the native long
        // click would pop a context menu and cancel the touch
        // sequence. TV keeps defaults (remote has no long press).
        if (!isTv) {
            webView.setLongClickable(false);
            // Phone: no system default focus highlight overlay.
            // Tapping play/pause flashed a pale overlay over the
            // whole video (Scott 2026-12-30 recording); the page
            // already kills tap-highlight/selection in CSS, this
            // closes the native focus-highlight path too. TV keeps
            // defaults (remote focus needs its highlight).
            webView.setDefaultFocusHighlightEnabled(false);
        }
        webView.setWebViewClient(new WebViewClient() {
            /**
             * Only the loopback app origin may load in this WebView
             * (the JS bridge is exposed to whatever page is loaded).
             * External http(s) links go to the system browser; other
             * schemes are dropped.
             */
            @Override
            public boolean shouldOverrideUrlLoading(WebView view,
                                                    WebResourceRequest request) {
                if (!request.isForMainFrame()) return false;
                Uri uri = request.getUrl();
                String host = uri.getHost();
                if ("127.0.0.1".equals(host) || "localhost".equals(host)) {
                    return false;
                }
                String scheme = uri.getScheme();
                if ("http".equals(scheme) || "https".equals(scheme)) {
                    try {
                        startActivity(new Intent(Intent.ACTION_VIEW, uri));
                    } catch (Exception ignored) {
                        // No browser available — drop the link.
                    }
                }
                return true;
            }
        });
        webView.addJavascriptInterface(new Bridge(), "MeowWatchAndroid");
        setContentView(webView);

        final String dataDir = getFilesDir().getAbsolutePath();
        new Thread(() -> {
            try {
                final String url = Mobile.start(dataDir);
                backendUrl = url;
                // Explicit platform marker: frontend must not guess the
                // platform from viewport width (desktop narrow windows
                // differ). TV also gets the real screen size/density as
                // diagnostics; frontend scaling is pure CSS by viewport
                // and must not depend on these numbers.
                String marker = "platform=" + (isTv ? "tv" : "android");
                if (isTv) {
                    DisplayMetrics dm = getResources().getDisplayMetrics();
                    marker += "&sw=" + dm.widthPixels
                            + "&sh=" + dm.heightPixels
                            + "&density=" + dm.density;
                }
                final String androidUrl = url + (url.contains("?") ? "&" : "?")
                        + marker;
                runOnUiThread(() -> webView.loadUrl(androidUrl));
            } catch (final Exception e) {
                runOnUiThread(() -> showError(e));
            }
        }, "meowwatch-backend").start();
    }

    /** Android only accepts PiP aspect ratios within ~0.4184..2.39. */
    private static Rational clampAspect(int w, int h) {
        if (w <= 0 || h <= 0) return new Rational(16, 9);
        double ratio = (double) w / h;
        if (ratio > 2.39) return new Rational(239, 100);
        if (ratio < 0.4184) return new Rational(100, 239);
        int g = gcd(w, h);
        return new Rational(w / g, h / g);
    }

    private static int gcd(int a, int b) {
        return b == 0 ? a : gcd(b, a % b);
    }

    private void backupResult(boolean ok, String message) {
        String js = "window.meowBackupResult && window.meowBackupResult("
                + ok + "," + org.json.JSONObject.quote(message) + ")";
        runOnUiThread(() -> {
            if (webView != null) webView.evaluateJavascript(js, null);
        });
    }

    @Override
    protected void onActivityResult(int requestCode, int resultCode, Intent data) {
        super.onActivityResult(requestCode, resultCode, data);
        if (requestCode != REQ_EXPORT_BACKUP && requestCode != REQ_IMPORT_BACKUP) return;
        Uri uri = (resultCode == RESULT_OK && data != null) ? data.getData() : null;
        if (uri == null) {
            backupResult(false, ""); // user cancelled: page stays silent
            return;
        }
        if (backendUrl == null) {
            backupResult(false, "后端还没准备好，再试一次吧");
            return;
        }
        new Thread(() -> {
            try {
                if (requestCode == REQ_EXPORT_BACKUP) {
                    byte[] zip = httpGet(backendUrl + "/api/backup/export");
                    try (java.io.OutputStream out =
                                 getContentResolver().openOutputStream(uri, "wt")) {
                        if (out == null) throw new java.io.IOException("no stream");
                        out.write(zip);
                    }
                    backupResult(true, "导出好啦，备份在你选的位置");
                } else {
                    byte[] zip;
                    try (java.io.InputStream in =
                                 getContentResolver().openInputStream(uri)) {
                        if (in == null) throw new java.io.IOException("no stream");
                        zip = readAll(in, 32 << 20);
                    }
                    String resp = httpPost(backendUrl + "/api/backup/import", zip);
                    if (resp.contains("\"ok\"")) {
                        backupResult(true, "imported");
                    } else {
                        backupResult(false, extractError(resp));
                    }
                }
            } catch (Exception e) {
                backupResult(false, requestCode == REQ_EXPORT_BACKUP
                        ? "导出失败啦，再试一次吧" : "导入失败啦，再试一次吧");
            }
        }, "meowwatch-backup").start();
    }

    private static byte[] httpGet(String url) throws Exception {
        java.net.HttpURLConnection c =
                (java.net.HttpURLConnection) new java.net.URL(url).openConnection();
        c.setConnectTimeout(10000);
        c.setReadTimeout(30000);
        try (java.io.InputStream in = c.getInputStream()) {
            return readAll(in, 64 << 20);
        } finally {
            c.disconnect();
        }
    }

    private static String httpPost(String url, byte[] body) throws Exception {
        java.net.HttpURLConnection c =
                (java.net.HttpURLConnection) new java.net.URL(url).openConnection();
        c.setConnectTimeout(10000);
        c.setReadTimeout(30000);
        c.setRequestMethod("POST");
        c.setDoOutput(true);
        c.setRequestProperty("Content-Type", "application/zip");
        try (java.io.OutputStream out = c.getOutputStream()) {
            out.write(body);
        }
        java.io.InputStream in = c.getResponseCode() < 400
                ? c.getInputStream() : c.getErrorStream();
        try {
            return new String(readAll(in, 1 << 20), "UTF-8");
        } finally {
            c.disconnect();
        }
    }

    private static byte[] readAll(java.io.InputStream in, int cap) throws Exception {
        java.io.ByteArrayOutputStream buf = new java.io.ByteArrayOutputStream();
        byte[] chunk = new byte[8192];
        int n;
        while ((n = in.read(chunk)) > 0) {
            buf.write(chunk, 0, n);
            if (buf.size() > cap) throw new java.io.IOException("too large");
        }
        return buf.toByteArray();
    }

    private static String extractError(String json) {
        try {
            String err = new org.json.JSONObject(json).optString("error", "");
            return err.isEmpty() ? "导入失败啦，再试一次吧" : err;
        } catch (Exception e) {
            return "导入失败啦，再试一次吧";
        }
    }

    private void showError(Exception e) {
        TextView view = new TextView(this);
        view.setText("喵看后端启动失败:\n" + e.getMessage());
        view.setTextColor(Color.WHITE);
        view.setPadding(48, 48, 48, 48);
        setContentView(view);
    }

    /**
     * Landscape + immersive system bars, in lockstep with the page's
     * fs-mode layout layer. Exit restores sensor orientation (the
     * user's rotation lock still wins) and the bars.
     */
    private void applyFullscreen(boolean on) {
        fullscreen = on;
        Window window = getWindow();
        if (on) {
            setRequestedOrientation(ActivityInfo.SCREEN_ORIENTATION_SENSOR_LANDSCAPE);
            updateKeepScreenOn();
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
                window.setDecorFitsSystemWindows(false);
                WindowInsetsController controller = window.getInsetsController();
                if (controller != null) {
                    controller.hide(WindowInsets.Type.systemBars());
                    controller.setSystemBarsBehavior(
                            WindowInsetsController.BEHAVIOR_SHOW_TRANSIENT_BARS_BY_SWIPE);
                }
            } else {
                window.getDecorView().setSystemUiVisibility(
                        View.SYSTEM_UI_FLAG_IMMERSIVE_STICKY
                                | View.SYSTEM_UI_FLAG_FULLSCREEN
                                | View.SYSTEM_UI_FLAG_HIDE_NAVIGATION
                                | View.SYSTEM_UI_FLAG_LAYOUT_FULLSCREEN
                                | View.SYSTEM_UI_FLAG_LAYOUT_HIDE_NAVIGATION
                                | View.SYSTEM_UI_FLAG_LAYOUT_STABLE);
            }
        } else {
            // TV stays landscape after leaving fullscreen.
            setRequestedOrientation(isTv
                    ? ActivityInfo.SCREEN_ORIENTATION_SENSOR_LANDSCAPE
                    : ActivityInfo.SCREEN_ORIENTATION_UNSPECIFIED);
            updateKeepScreenOn();
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
                window.setDecorFitsSystemWindows(true);
                WindowInsetsController controller = window.getInsetsController();
                if (controller != null) {
                    controller.show(WindowInsets.Type.systemBars());
                }
            } else {
                window.getDecorView().setSystemUiVisibility(View.SYSTEM_UI_FLAG_VISIBLE);
            }
        }
    }

    private void updateKeepScreenOn() {
        if (fullscreen || keepAwake) {
            getWindow().addFlags(WindowManager.LayoutParams.FLAG_KEEP_SCREEN_ON);
        } else {
            getWindow().clearFlags(WindowManager.LayoutParams.FLAG_KEEP_SCREEN_ON);
        }
    }

    @Override
    public void onPictureInPictureModeChanged(boolean inPip, Configuration newConfig) {
        super.onPictureInPictureModeChanged(inPip, newConfig);
        // Page switches to video-only layout inside the PiP window.
        if (webView != null) {
            webView.evaluateJavascript(
                    "document.body.classList.toggle('pip-mode'," + inPip + ")", null);
        }
    }

    @Override
    public void onBackPressed() {
        if (fullscreen) {
            // Back exits fullscreen first; the page keeps its state in
            // sync through the same setFullscreen entry point.
            if (webView != null) {
                webView.evaluateJavascript(
                        "window.meowSetFullscreen && window.meowSetFullscreen(false)", null);
            } else {
                applyFullscreen(false);
            }
        } else if (webView != null) {
            // Layered back (test10): the page owns a view stack —
            // close dialog, else go back one page; only at the root
            // view does it return false and we exit the app. The SPA
            // never pushState()s, so WebView history is not the stack.
            webView.evaluateJavascript(
                    "(function(){try{return !!(window.meowHandleBack"
                            + "&&window.meowHandleBack());}catch(e){return false;}})()",
                    value -> {
                        if (!"true".equals(value)) finish();
                    });
        } else {
            super.onBackPressed();
        }
    }

    @Override
    protected void onPause() {
        super.onPause();
        // In PiP the activity is paused but must keep rendering video.
        if (webView != null && !isInPictureInPictureMode()) {
            webView.onPause();
        }
    }

    @Override
    protected void onResume() {
        super.onResume();
        if (webView != null) {
            webView.onResume();
        }
    }
}
