package io.github.drnoisewater.courier;

import android.Manifest;
import android.app.Activity;
import android.app.AlertDialog;
import android.app.DownloadManager;
import android.content.ActivityNotFoundException;
import android.content.ClipData;
import android.content.ClipboardManager;
import android.content.ComponentName;
import android.content.Intent;
import android.content.pm.PackageManager;
import android.net.Uri;
import android.os.Build;
import android.os.Bundle;
import android.view.Gravity;
import android.webkit.JavascriptInterface;
import android.webkit.JsPromptResult;
import android.webkit.JsResult;
import android.webkit.PermissionRequest;
import android.webkit.RenderProcessGoneDetail;
import android.webkit.WebChromeClient;
import android.webkit.WebResourceRequest;
import android.webkit.WebSettings;
import android.webkit.WebView;
import android.webkit.WebViewClient;
import android.widget.EditText;
import android.widget.FrameLayout;
import android.widget.TextView;
import android.widget.Toast;

import org.json.JSONObject;

import java.util.ArrayList;
import java.util.List;

/** A full-screen WebView on the control panel the core serves. */
public class MainActivity extends Activity {
    private static final int PICK = 1, CAPTURE = 2, NOTIFY = 3;

    private static MainActivity current; // main thread only

    private FrameLayout root;
    private TextView message;
    private WebView web;
    private Uri url; // the core's page; null until it has started
    private boolean loaded, telling;
    private String pickKey = "";
    private PermissionRequest capture;
    private AlertDialog dialog;

    @Override
    protected void onCreate(Bundle saved) {
        super.onCreate(saved);
        current = this;
        root = new FrameLayout(this);
        message = new TextView(this);
        message.setTextColor(getColor(R.color.text));
        message.setTextSize(16);
        message.setGravity(Gravity.CENTER);
        message.setPadding(48, 48, 48, 48);
        message.setTextIsSelectable(true);
        message.setText("Starting Courier…");
        root.addView(message);
        setContentView(root);

        startForegroundService(new Intent(this, CourierService.class));
        showCore();

        if (saved != null) {
            pickKey = saved.getString("pickKey", "");
        } else {
            // From the recents list the old share intent comes back; don't send it again.
            if ((getIntent().getFlags() & Intent.FLAG_ACTIVITY_LAUNCHED_FROM_HISTORY) == 0) share(getIntent());
            askToNotify();
        }
    }

    @Override
    protected void onNewIntent(Intent intent) {
        super.onNewIntent(intent);
        share(intent);
    }

    @Override
    protected void onSaveInstanceState(Bundle out) {
        super.onSaveInstanceState(out);
        out.putString("pickKey", pickKey);
    }

    @Override
    protected void onDestroy() {
        if (current == this) current = null;
        dropWeb();
        super.onDestroy();
        // After a failed start, only a fresh process can try again.
        String result = CourierService.result;
        if (isFinishing() && result != null && !result.startsWith("http")) System.exit(0);
    }

    static void coreReady() {
        if (current != null) current.showCore();
    }

    static void close() {
        if (current != null) current.finishAndRemoveTask();
    }

    private void showCore() {
        String result = CourierService.result;
        if (result == null || web != null) return;
        if (!result.startsWith("http")) {
            message.setText("Courier couldn't start.\n\n" + result.replaceFirst("^error: ", "")
                    + "\n\nClose the app and open it again to retry.");
            return;
        }
        url = Uri.parse(result);
        openWeb();
    }

    private void openWeb() {
        web = new WebView(this);
        web.setBackgroundColor(getColor(R.color.bg));
        WebSettings s = web.getSettings();
        s.setJavaScriptEnabled(true);
        s.setDomStorageEnabled(true);
        s.setAllowFileAccess(false);
        s.setAllowContentAccess(false);
        s.setMediaPlaybackRequiresUserGesture(false); // the recorder's preview starts after an await
        web.addJavascriptInterface(new Bridge(), "CourierAndroid");
        web.setWebViewClient(new Client());
        web.setWebChromeClient(new Chrome());
        root.addView(web);
        web.loadUrl(url.toString());
    }

    private void dropWeb() {
        if (dialog != null) dialog.dismiss();
        capture = null;
        loaded = telling = false;
        if (web == null) return;
        root.removeView(web);
        web.destroy();
        web = null;
    }

    private boolean ours(Uri u) {
        return url != null && "http".equals(u.getScheme()) && "127.0.0.1".equals(u.getHost()) && u.getPort() == url.getPort();
    }

    private class Client extends WebViewClient {
        @Override
        public boolean shouldOverrideUrlLoading(WebView view, WebResourceRequest request) {
            Uri u = request.getUrl();
            if (ours(u)) return false;
            if ("http".equals(u.getScheme()) || "https".equals(u.getScheme())) {
                start(new Intent(Intent.ACTION_VIEW, u));
            }
            return true;
        }

        @Override
        public void onPageFinished(WebView view, String finished) {
            if (view != web) return;
            loaded = true;
            deliverShared();
        }

        @Override
        public boolean onRenderProcessGone(WebView view, RenderProcessGoneDetail detail) {
            if (view == web) {
                dropWeb();
                openWeb();
            }
            return true; // otherwise the whole app, core included, is killed
        }
    }

    private class Chrome extends WebChromeClient {
        @Override
        public void onPermissionRequest(PermissionRequest request) {
            if (!ours(request.getOrigin()) || capture != null) {
                request.deny();
                return;
            }
            List<String> missing = new ArrayList<>();
            for (String resource : request.getResources()) {
                String permission = permissionFor(resource);
                if (permission != null && checkSelfPermission(permission) != PackageManager.PERMISSION_GRANTED) {
                    missing.add(permission);
                }
            }
            capture = request;
            if (missing.isEmpty()) answerCapture();
            else requestPermissions(missing.toArray(new String[0]), CAPTURE);
        }

        @Override
        public void onPermissionRequestCanceled(PermissionRequest request) {
            if (request == capture) capture = null;
        }

        @Override
        public boolean onJsAlert(WebView view, String page, String text, JsResult result) {
            return ask(text, result, null, false);
        }

        @Override
        public boolean onJsConfirm(WebView view, String page, String text, JsResult result) {
            return ask(text, result, null, true);
        }

        @Override
        public boolean onJsPrompt(WebView view, String page, String text, String value, JsPromptResult result) {
            EditText input = new EditText(MainActivity.this);
            input.setText(value);
            return ask(text, result, input, true);
        }
    }

    // Our own dialogs, so they aren't headed "The page at http://127.0.0.1…". Every path must answer the result.
    private boolean ask(String text, JsResult result, EditText input, boolean canCancel) {
        AlertDialog.Builder b = new AlertDialog.Builder(this)
                .setMessage(text)
                .setView(input)
                .setPositiveButton(android.R.string.ok, (d, which) -> {
                    if (input != null) ((JsPromptResult) result).confirm(input.getText().toString());
                    else result.confirm();
                })
                .setOnCancelListener(d -> result.cancel());
        if (canCancel) b.setNegativeButton(android.R.string.cancel, (d, which) -> result.cancel());
        dialog = b.show();
        return true;
    }

    private static String permissionFor(String resource) {
        return switch (resource) {
            case PermissionRequest.RESOURCE_AUDIO_CAPTURE -> Manifest.permission.RECORD_AUDIO;
            case PermissionRequest.RESOURCE_VIDEO_CAPTURE -> Manifest.permission.CAMERA;
            default -> null;
        };
    }

    private void answerCapture() {
        if (capture == null) return;
        List<String> granted = new ArrayList<>();
        for (String resource : capture.getResources()) {
            String permission = permissionFor(resource);
            if (permission != null && checkSelfPermission(permission) == PackageManager.PERMISSION_GRANTED) {
                granted.add(resource);
            }
        }
        if (granted.isEmpty()) capture.deny();
        else capture.grant(granted.toArray(new String[0]));
        capture = null;
    }

    @Override
    public void onRequestPermissionsResult(int code, String[] permissions, int[] results) {
        if (code == CAPTURE) answerCapture();
    }

    private void askToNotify() {
        if (Build.VERSION.SDK_INT < 33 || getPreferences(MODE_PRIVATE).getBoolean("askedNotify", false)) return;
        getPreferences(MODE_PRIVATE).edit().putBoolean("askedNotify", true).apply();
        requestPermissions(new String[]{Manifest.permission.POST_NOTIFICATIONS}, NOTIFY);
    }

    @Override
    @SuppressWarnings("deprecation") // the replacements need API 33 or AndroidX
    public void onBackPressed() {
        String result = CourierService.result;
        if (result != null && !result.startsWith("http")) {
            finish();
        } else if (web == null || !loaded) {
            moveTaskToBack(true);
        } else {
            web.evaluateJavascript("!!(window.onBack && window.onBack())", open -> {
                if (!"true".equals(open)) moveTaskToBack(true);
            });
        }
    }

    @SuppressWarnings("deprecation") // getParcelableExtra's typed form needs API 33
    private void share(Intent intent) {
        String action = intent.getAction();
        List<Uri> uris = new ArrayList<>();
        if (Intent.ACTION_SEND.equals(action)) {
            Uri uri = intent.getParcelableExtra(Intent.EXTRA_STREAM);
            if (uri != null) uris.add(uri);
        } else if (Intent.ACTION_SEND_MULTIPLE.equals(action)) {
            List<Uri> list = intent.getParcelableArrayListExtra(Intent.EXTRA_STREAM);
            if (list != null) for (Uri uri : list) if (uri != null) uris.add(uri);
        } else {
            return;
        }
        if (uris.isEmpty()) toast("Courier can only send files from the Share menu.");
        else Shares.copy(this, uris, "");
    }

    @Override
    protected void onActivityResult(int code, int result, Intent data) {
        if (code != PICK || result != RESULT_OK || data == null) return;
        List<Uri> uris = new ArrayList<>();
        ClipData clip = data.getClipData();
        if (clip != null) {
            for (int i = 0; i < clip.getItemCount(); i++) uris.add(clip.getItemAt(i).getUri());
        } else if (data.getData() != null) {
            uris.add(data.getData());
        }
        if (!uris.isEmpty()) Shares.copy(this, uris, pickKey);
    }

    /** Tells the page about copied files, waiting until the page is able to hear it. */
    static void deliverShared() {
        MainActivity a = current;
        String key = Shares.ready;
        if (a == null || key == null || !a.loaded || a.telling) return;
        WebView view = a.web;
        a.telling = true; // one question at a time, or the page could be told twice
        view.evaluateJavascript("typeof window.onSharedFiles === 'function' && (window.onSharedFiles("
                + JSONObject.quote(key) + "), true)", told -> {
            if (view != a.web) return;
            if ("true".equals(told)) {
                a.telling = false;
                if (key.equals(Shares.ready)) Shares.ready = null;
                else deliverShared(); // newer files arrived meanwhile
            } else {
                view.postDelayed(() -> {
                    a.telling = false;
                    deliverShared();
                }, 500);
            }
        });
    }

    private void start(Intent intent) {
        try {
            startActivity(intent);
        } catch (ActivityNotFoundException e) {
            toast("No app on this phone can open that.");
        }
    }

    private void toast(String text) {
        Toast.makeText(this, text, Toast.LENGTH_LONG).show();
    }

    // Methods here run on a WebView thread, not the main one.
    private class Bridge {
        @JavascriptInterface
        public void pickFiles(String friendKey) {
            runOnUiThread(() -> {
                pickKey = friendKey;
                Intent pick = new Intent(Intent.ACTION_OPEN_DOCUMENT)
                        .addCategory(Intent.CATEGORY_OPENABLE)
                        .setType("*/*")
                        .putExtra(Intent.EXTRA_ALLOW_MULTIPLE, true);
                try {
                    startActivityForResult(pick, PICK);
                } catch (ActivityNotFoundException e) {
                    toast("This phone has no file picker.");
                }
            });
        }

        @JavascriptInterface
        public void openReceived() {
            runOnUiThread(() -> {
                Uri folder = Uri.parse("content://com.android.externalstorage.documents/document/primary%3ADownload%2FCourier%20Received");
                try {
                    startActivity(new Intent(Intent.ACTION_VIEW).setDataAndType(folder, "vnd.android.document/directory"));
                } catch (ActivityNotFoundException | SecurityException e) {
                    start(new Intent(DownloadManager.ACTION_VIEW_DOWNLOADS));
                }
            });
        }

        @JavascriptInterface
        public void shareText(String text) {
            runOnUiThread(() -> {
                Intent send = new Intent(Intent.ACTION_SEND).setType("text/plain").putExtra(Intent.EXTRA_TEXT, text);
                start(Intent.createChooser(send, null).putExtra(Intent.EXTRA_EXCLUDE_COMPONENTS,
                        new ComponentName[]{getComponentName()}));
            });
        }

        /** Nobody touches the screen while playing guitar, and Android cuts the mic when it goes dark. */
        @JavascriptInterface
        public void keepScreenOn(boolean on) {
            runOnUiThread(() -> root.setKeepScreenOn(on));
        }

        @JavascriptInterface
        public void copy(String text) {
            runOnUiThread(() -> getSystemService(ClipboardManager.class)
                    .setPrimaryClip(ClipData.newPlainText("Courier", text)));
        }
    }
}
