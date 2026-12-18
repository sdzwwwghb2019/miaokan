package com.meowwatch.app;

import android.app.Activity;
import android.app.UiModeManager;
import android.app.PictureInPictureParams;
import android.content.pm.ActivityInfo;
import android.content.Intent;
import android.content.pm.PackageManager;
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
