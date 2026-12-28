package io.github.drnoisewater.courier;

import android.app.AlarmManager;
import android.app.PendingIntent;
import android.content.BroadcastReceiver;
import android.content.Context;
import android.content.Intent;
import android.os.PowerManager;
import android.os.SystemClock;

/**
 * Wakes a sleeping phone now and then. The core notices by itself that it slept and reconnects,
 * so staying awake for a moment is all there is to do.
 */
public class WakeReceiver extends BroadcastReceiver {
    private static final long EVERY = 10 * 60_000;

    static void schedule(Context context) {
        // Inexact, so it needs no exact-alarm permission.
        context.getSystemService(AlarmManager.class).setAndAllowWhileIdle(
                AlarmManager.ELAPSED_REALTIME_WAKEUP, SystemClock.elapsedRealtime() + EVERY, pending(context));
    }

    static void cancel(Context context) {
        context.getSystemService(AlarmManager.class).cancel(pending(context));
    }

    private static PendingIntent pending(Context context) {
        return PendingIntent.getBroadcast(context, 0, new Intent(context, WakeReceiver.class),
                PendingIntent.FLAG_IMMUTABLE);
    }

    @Override
    public void onReceive(Context context, Intent intent) {
        if (!CourierService.running) {
            // The process was killed. Android usually refuses this from the background; then leave it be.
            try {
                context.startForegroundService(new Intent(context, CourierService.class));
            } catch (IllegalStateException e) {
                // not allowed now
            }
            return;
        }
        context.getSystemService(PowerManager.class)
                .newWakeLock(PowerManager.PARTIAL_WAKE_LOCK, "courier:wake")
                .acquire(30_000);
        schedule(context);
    }
}
