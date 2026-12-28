package io.github.drnoisewater.courier;

import android.app.Activity;
import android.app.Notification;
import android.app.NotificationManager;
import android.app.PendingIntent;
import android.content.Context;
import android.content.Intent;
import android.content.SharedPreferences;
import android.content.pm.PackageInstaller;
import android.os.Build;
import android.os.FileUtils;
import android.os.Handler;
import android.os.Looper;
import android.os.SystemClock;
import android.widget.Toast;

import java.io.File;
import java.io.FileInputStream;
import java.io.IOException;
import java.io.InputStream;
import java.io.OutputStream;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;

/**
 * Installs the APK the core downloaded and verified. Everything here runs on the main thread except
 * writing the file into the install session.
 */
final class Updater {
    static final String INSTALL = "io.github.drnoisewater.courier.INSTALL_UPDATE";
    private static final int NOTIFICATION = 2;
    private static final long CONFIRM_TIME = 10 * 60_000;

    private static final ExecutorService worker = Executors.newSingleThreadExecutor();
    private static final Handler main = new Handler(Looper.getMainLooper());
    private static boolean writing; // one session at a time
    private static boolean byPerson; // the session in flight was asked for by someone
    private static long confirmSince; // the phone's "install?" question was opened; 0 = not open

    /*
     * Saved, because the process may be gone when the notification is tapped:
     *   version, path  the update waiting to be installed
     *   now            someone asked for it and it isn't committed yet
     *   asked          they were sent to Settings to allow it
     *   told           the "ready" notification has been shown
     *   needsTap       the phone wants to ask, so don't try again until the next event or a tap
     *   session        the install session whose results we accept
     */
    private static SharedPreferences saved(Context context) {
        return context.getSharedPreferences("update", Context.MODE_PRIVATE);
    }

    static void offer(Context context, boolean now, String version, String path) {
        Context app = context.getApplicationContext();
        main.post(() -> {
            SharedPreferences.Editor e = saved(app).edit();
            if (!version.equals(saved(app).getString("version", null))) e.remove("now").remove("asked");
            if (now) e.putBoolean("now", true).remove("asked");
            e.putString("version", version).putString("path", path).remove("told").remove("needsTap").apply();
            proceed(app);
        });
    }

    /** The "ready" notification was tapped. MainActivity calls proceed once it's on screen. */
    static void tapped(Context context) {
        saved(context).edit().putBoolean("now", true).remove("asked").apply();
    }

    static void proceedSoon(Context context, long delay) {
        Context app = context.getApplicationContext();
        main.postDelayed(() -> proceed(app), delay);
    }

    static void proceed(Context context) {
        Context app = context.getApplicationContext();
        SharedPreferences s = saved(app);
        String path = s.getString("path", null);
        if (writing || path == null) return;
        File apk = new File(path);
        if (!apk.isFile()) {
            forget(app);
            return;
        }
        boolean now = s.getBoolean("now", false);
        // By itself, never while the app is in use or the phone's question may still be open.
        boolean confirming = confirmSince != 0 && SystemClock.elapsedRealtime() - confirmSince < CONFIRM_TIME;
        if (!now && (confirming || s.getBoolean("needsTap", false) || MainActivity.inUse())) return;
        if (!app.getPackageManager().canRequestPackageInstalls()) {
            mayNotInstall(app, now);
            return;
        }
        writing = true;
        confirmSince = 0;
        worker.execute(() -> install(app, apk));
    }

    private static void mayNotInstall(Context app, boolean now) {
        SharedPreferences s = saved(app);
        MainActivity activity = MainActivity.onScreen();
        boolean asked = s.getBoolean("asked", false);
        if (now && activity != null && !asked) {
            activity.explainUpdate();
        } else if (now && activity == null && asked) {
            // Still in Settings; MainActivity carries on when they come back.
        } else {
            if (now && asked) toast(app, "Courier wasn't allowed to install the update.");
            notAllowed(app);
        }
    }

    /** Falls back to the notification, without asking again. */
    static void notAllowed(Context context) {
        saved(context).edit().remove("now").remove("asked").apply();
        ready(context.getApplicationContext());
    }

    static void sentToSettings(Context context) {
        saved(context).edit().putBoolean("asked", true).apply();
    }

    private static void install(Context app, File apk) {
        PackageInstaller installer = app.getPackageManager().getPackageInstaller();
        int id = -1;
        try {
            abandonAll(app);
            PackageInstaller.SessionParams params =
                    new PackageInstaller.SessionParams(PackageInstaller.SessionParams.MODE_FULL_INSTALL);
            params.setAppPackageName(app.getPackageName());
            params.setSize(apk.length());
            if (Build.VERSION.SDK_INT >= 31) {
                params.setRequireUserAction(PackageInstaller.SessionParams.USER_ACTION_NOT_REQUIRED);
            }
            id = installer.createSession(params);
            try (PackageInstaller.Session session = installer.openSession(id)) {
                try (InputStream in = new FileInputStream(apk);
                     OutputStream out = session.openWrite("courier.apk", 0, apk.length())) {
                    FileUtils.copy(in, out);
                    session.fsync(out);
                }
                int created = id;
                main.post(() -> commit(app, apk, created));
            }
        } catch (IOException | RuntimeException e) {
            abandon(installer, id);
            boolean full = apk.getParentFile().getUsableSpace() < 2 * apk.length();
            main.post(() -> {
                writing = false;
                failed(app, full ? "Not enough free space on the phone." : String.valueOf(e.getMessage()));
            });
        }
    }

    // On the main thread, so nobody can open the app between the check and the commit.
    private static void commit(Context app, File apk, int id) {
        writing = false;
        PackageInstaller installer = app.getPackageManager().getPackageInstaller();
        SharedPreferences s = saved(app);
        boolean now = s.getBoolean("now", false);
        if (!apk.getPath().equals(s.getString("path", null))) { // a newer one arrived meanwhile
            abandon(installer, id);
            proceed(app);
            return;
        }
        if (!now && MainActivity.inUse()) { // opened while we were writing; wait for the next stop
            abandon(installer, id);
            return;
        }
        byPerson = now;
        s.edit().putInt("session", id).remove("now").remove("asked").apply();
        try (PackageInstaller.Session session = installer.openSession(id)) {
            // The system fills in the result, so the intent has to be mutable.
            int flags = PendingIntent.FLAG_UPDATE_CURRENT
                    | (Build.VERSION.SDK_INT >= 31 ? PendingIntent.FLAG_MUTABLE : 0);
            session.commit(PendingIntent.getBroadcast(app, id, new Intent(app, InstallReceiver.class), flags)
                    .getIntentSender());
        } catch (IOException | RuntimeException e) {
            abandon(installer, id);
            failed(app, String.valueOf(e.getMessage()));
        }
    }

    /** What the system says about our session. */
    @SuppressWarnings("deprecation") // getParcelableExtra's typed form needs API 33
    static void result(Context context, Intent intent) {
        Context app = context.getApplicationContext();
        int id = intent.getIntExtra(PackageInstaller.EXTRA_SESSION_ID, -1);
        if (id == -1 || id != saved(app).getInt("session", -1)) return;
        int status = intent.getIntExtra(PackageInstaller.EXTRA_STATUS, PackageInstaller.STATUS_FAILURE);
        switch (status) {
            case PackageInstaller.STATUS_PENDING_USER_ACTION -> {
                Intent confirm = intent.getParcelableExtra(Intent.EXTRA_INTENT);
                Activity activity = MainActivity.onScreen();
                if (byPerson && activity != null && confirm != null) {
                    confirmSince = SystemClock.elapsedRealtime();
                    activity.startActivity(confirm);
                } else { // don't open anything from the background; a tap starts over
                    saved(app).edit().remove("session").putBoolean("needsTap", true).apply();
                    abandon(app.getPackageManager().getPackageInstaller(), id);
                    ready(app);
                }
            }
            case PackageInstaller.STATUS_SUCCESS -> forget(app);
            case PackageInstaller.STATUS_FAILURE_ABORTED -> failed(app, "It was cancelled.");
            case PackageInstaller.STATUS_FAILURE_STORAGE -> failed(app, "Not enough free space on the phone.");
            case PackageInstaller.STATUS_FAILURE_BLOCKED -> failed(app, "The phone blocked it.");
            case PackageInstaller.STATUS_FAILURE_CONFLICT, PackageInstaller.STATUS_FAILURE_INCOMPATIBLE ->
                    failed(app, "It doesn't match the Courier installed on this phone.");
            case PackageInstaller.STATUS_FAILURE_INVALID -> failed(app, "The downloaded file is damaged.");
            default -> failed(app, intent.getStringExtra(PackageInstaller.EXTRA_STATUS_MESSAGE));
        }
    }

    // No retrying here: the core sends the event again later.
    private static void failed(Context app, String reason) {
        forget(app);
        String text = "Courier couldn't update. " + (reason == null ? "" : reason);
        if (MainActivity.onScreen() != null) toast(app, text);
        else notify(app, text, new Intent(app, MainActivity.class));
    }

    private static void ready(Context app) {
        SharedPreferences s = saved(app);
        String version = s.getString("version", null);
        if (version == null || s.getBoolean("told", false)) return;
        s.edit().putBoolean("told", true).apply();
        notify(app, "Courier " + version + " is ready. Tap to install.",
                new Intent(app, MainActivity.class).setAction(INSTALL));
    }

    private static void notify(Context app, String text, Intent open) {
        Notification n = new Notification.Builder(app, CourierService.MESSAGES)
                .setSmallIcon(R.drawable.ic_notify)
                .setColor(app.getColor(R.color.blue))
                .setContentTitle("Courier update")
                .setContentText(text)
                .setStyle(new Notification.BigTextStyle().bigText(text))
                .setContentIntent(PendingIntent.getActivity(app, 1, open, PendingIntent.FLAG_IMMUTABLE))
                .setAutoCancel(true)
                .setOnlyAlertOnce(true)
                .build();
        app.getSystemService(NotificationManager.class).notify(NOTIFICATION, n);
    }

    /** Drops the waiting update and its notification. */
    static void forget(Context context) {
        saved(context).edit().clear().apply();
        confirmSince = 0;
        context.getSystemService(NotificationManager.class).cancel(NOTIFICATION);
    }

    private static void abandonAll(Context app) {
        PackageInstaller installer = app.getPackageManager().getPackageInstaller();
        saved(app).edit().remove("session").apply(); // their "aborted" results are not news
        for (PackageInstaller.SessionInfo info : installer.getMySessions()) abandon(installer, info.getSessionId());
    }

    private static void abandon(PackageInstaller installer, int id) {
        if (id == -1) return;
        try {
            installer.abandonSession(id);
        } catch (RuntimeException e) {
            // already gone
        }
    }

    private static void toast(Context app, String text) {
        Toast.makeText(app, text, Toast.LENGTH_LONG).show();
    }
}
