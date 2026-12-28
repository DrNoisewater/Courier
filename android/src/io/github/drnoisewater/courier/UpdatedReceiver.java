package io.github.drnoisewater.courier;

import android.content.BroadcastReceiver;
import android.content.Context;
import android.content.Intent;

import java.io.File;

/** An update kills the app. Start it again if it was running, and tidy up. */
public class UpdatedReceiver extends BroadcastReceiver {
    @Override
    public void onReceive(Context context, Intent intent) {
        if (!Intent.ACTION_MY_PACKAGE_REPLACED.equals(intent.getAction())) return;
        Updater.forget(context);
        File[] leftovers = new File(context.getFilesDir(), "courier/update").listFiles();
        if (leftovers != null) for (File f : leftovers) f.delete();
        if (CourierService.wasRunning(context)) {
            context.startForegroundService(new Intent(context, CourierService.class));
        }
    }
}
