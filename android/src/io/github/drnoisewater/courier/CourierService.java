package io.github.drnoisewater.courier;

import android.app.Notification;
import android.app.NotificationChannel;
import android.app.NotificationManager;
import android.app.PendingIntent;
import android.app.Service;
import android.content.Context;
import android.content.Intent;
import android.content.pm.ServiceInfo;
import android.net.ConnectivityManager;
import android.net.LinkAddress;
import android.net.LinkProperties;
import android.net.Network;
import android.net.NetworkCapabilities;
import android.net.NetworkRequest;
import android.os.Build;
import android.os.Environment;
import android.os.Handler;
import android.os.HandlerThread;
import android.os.IBinder;
import android.os.Looper;
import android.os.PowerManager;
import android.os.Process;
import android.provider.Settings;

import java.io.File;
import java.net.InetAddress;
import java.util.TimeZone;
import java.util.TreeSet;

import static java.nio.charset.StandardCharsets.UTF_8;

/** Keeps the Go core alive and turns its events into Android notifications. */
public class CourierService extends Service {
    private static final String RUNNING = "running";
    static final String MESSAGES = "messages";

    // Set once per process: "http://127.0.0.1:PORT/?t=TOKEN" or "error: <reason>".
    static volatile String result;
    static boolean running; // main thread only
    private static boolean started; // Core.start may only be called once

    private final Handler main = new Handler(Looper.getMainLooper());
    private Handler worker; // Core.start and Core.network, in order
    private PowerManager.WakeLock wake;
    private ConnectivityManager connectivity;
    private ConnectivityManager.NetworkCallback defaultCallback, anyCallback;
    private String addrs = "";
    private int nextId = (int) (System.currentTimeMillis() / 1000);

    @Override
    public void onCreate() {
        super.onCreate();
        NotificationManager nm = getSystemService(NotificationManager.class);
        nm.createNotificationChannel(new NotificationChannel(RUNNING, "Courier is running", NotificationManager.IMPORTANCE_LOW));
        nm.createNotificationChannel(new NotificationChannel(MESSAGES, "Files and messages", NotificationManager.IMPORTANCE_DEFAULT));
        Notification n = notification(RUNNING, "Courier is running", null).setOngoing(true).build();
        if (Build.VERSION.SDK_INT >= 34) {
            startForeground(1, n, ServiceInfo.FOREGROUND_SERVICE_TYPE_SPECIAL_USE);
        } else {
            startForeground(1, n);
        }
        running = true;
        rememberRunning(this, true);
        WakeReceiver.schedule(this);
        wake = getSystemService(PowerManager.class).newWakeLock(PowerManager.PARTIAL_WAKE_LOCK, "courier:transfer");
        wake.setReferenceCounted(false);
        connectivity = getSystemService(ConnectivityManager.class);
        HandlerThread thread = new HandlerThread("courier-core");
        thread.start();
        worker = new Handler(thread.getLooper());
        worker.post(this::startCore);
    }

    @Override
    public int onStartCommand(Intent intent, int flags, int startId) {
        return START_STICKY;
    }

    @Override
    public IBinder onBind(Intent intent) {
        return null;
    }

    @Override
    public void onDestroy() {
        running = false;
        WakeReceiver.cancel(this);
        if (defaultCallback != null) connectivity.unregisterNetworkCallback(defaultCallback);
        if (anyCallback != null) connectivity.unregisterNetworkCallback(anyCallback);
        worker.getLooper().quitSafely();
        super.onDestroy();
    }

    /** Whether to come back after an update: true from the first start until Quit. */
    static boolean wasRunning(Context context) {
        return context.getSharedPreferences("service", MODE_PRIVATE).getBoolean("running", false);
    }

    private static void rememberRunning(Context context, boolean running) {
        context.getSharedPreferences("service", MODE_PRIVATE).edit().putBoolean("running", running).commit();
    }

    private void startCore() {
        if (!started) {
            started = true;
            try {
                File data = new File(getFilesDir(), "courier");
                data.mkdirs();
                File receive = new File(Environment.getExternalStoragePublicDirectory(Environment.DIRECTORY_DOWNLOADS), "Courier Received");
                receive.mkdirs();
                String name = Settings.Global.getString(getContentResolver(), Settings.Global.DEVICE_NAME);
                if (name == null || name.isEmpty()) name = Build.MODEL;
                addrs = addresses();
                result = new String(Core.start(bytes(data.getPath()), bytes(receive.getPath()), bytes(name),
                        bytes(TimeZone.getDefault().getID()), bytes(addrs)), UTF_8);
            } catch (Throwable t) { // includes a library that won't load
                result = "error: " + t;
            }
            if (result.startsWith("http")) new Thread(this::events, "courier-events").start();
        }
        boolean ok = result.startsWith("http");
        main.post(() -> {
            MainActivity.coreReady();
            if (!ok) {
                stopForeground(STOP_FOREGROUND_REMOVE);
                stopSelf();
            }
        });
        if (ok) watchNetworks();
    }

    private void watchNetworks() {
        defaultCallback = networkCallback();
        connectivity.registerDefaultNetworkCallback(defaultCallback, worker);
        // The default callback misses changes on the other networks (mobile behind Wi-Fi, say).
        anyCallback = networkCallback();
        connectivity.registerNetworkCallback(
                new NetworkRequest.Builder().removeCapability(NetworkCapabilities.NET_CAPABILITY_NOT_VPN).build(),
                anyCallback, worker);
    }

    private ConnectivityManager.NetworkCallback networkCallback() {
        return new ConnectivityManager.NetworkCallback() {
            @Override
            public void onAvailable(Network network) {
                changed();
            }

            @Override
            public void onLost(Network network) {
                changed();
            }

            @Override
            public void onLinkPropertiesChanged(Network network, LinkProperties link) {
                changed();
            }
        };
    }

    private final Runnable refresh = () -> {
        String now = addresses();
        if (now.equals(addrs)) return;
        addrs = now;
        Core.network(bytes(now));
    };

    // Changes arrive in bursts, and a lost network can linger in the list for a moment.
    private void changed() {
        worker.removeCallbacks(refresh);
        worker.postDelayed(refresh, 500);
    }

    @SuppressWarnings("deprecation") // getAllNetworks: there is no other way to ask for them all at once
    private String addresses() {
        TreeSet<String> all = new TreeSet<>();
        for (Network network : connectivity.getAllNetworks()) {
            NetworkCapabilities caps = connectivity.getNetworkCapabilities(network);
            LinkProperties link = connectivity.getLinkProperties(network);
            if (caps == null || link == null || !caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET)) continue;
            for (LinkAddress address : link.getLinkAddresses()) {
                InetAddress ip = address.getAddress();
                if (ip.isLoopbackAddress() || ip.isLinkLocalAddress()) continue;
                all.add(ip.getHostAddress().split("%")[0]);
            }
        }
        return String.join(",", all);
    }

    private void events() {
        while (true) {
            byte[] raw = Core.nextEvent();
            if (raw == null) return;
            String[] event = new String(raw, UTF_8).split("\n", 3);
            switch (event[0]) {
                case "notify" -> {
                    String body = event.length > 2 ? event[2] : "";
                    Notification n = notification(MESSAGES, event.length > 1 ? event[1] : "Courier", body)
                            .setStyle(new Notification.BigTextStyle().bigText(body))
                            .setAutoCancel(true)
                            .build();
                    getSystemService(NotificationManager.class).notify(++nextId, n);
                }
                case "awake" -> wake.acquire(60_000);
                case "update" -> {
                    String[] update = new String(raw, UTF_8).split("\n", 4);
                    if (update.length == 4) Updater.offer(this, "now".equals(update[1]), update[2], update[3]);
                }
                case "quit" -> {
                    main.post(this::quit);
                    return;
                }
                default -> { }
            }
        }
    }

    private void quit() {
        running = false;
        rememberRunning(this, false);
        WakeReceiver.cancel(this);
        MainActivity.close();
        if (wake.isHeld()) wake.release();
        stopForeground(STOP_FOREGROUND_REMOVE);
        stopSelf();
        // The core can't be started twice in one process, so end it. The delay lets the stop reach the system.
        main.postDelayed(() -> Process.killProcess(Process.myPid()), 700);
    }

    private Notification.Builder notification(String channel, String title, String body) {
        PendingIntent open = PendingIntent.getActivity(this, 0, new Intent(this, MainActivity.class),
                PendingIntent.FLAG_IMMUTABLE);
        return new Notification.Builder(this, channel)
                .setSmallIcon(R.drawable.ic_notify)
                .setColor(getColor(R.color.blue))
                .setContentTitle(title)
                .setContentText(body)
                .setContentIntent(open);
    }

    private static byte[] bytes(String s) {
        return s.getBytes(UTF_8);
    }
}
