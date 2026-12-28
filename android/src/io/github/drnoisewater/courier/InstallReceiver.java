package io.github.drnoisewater.courier;

import android.content.BroadcastReceiver;
import android.content.Context;
import android.content.Intent;

/** Results of our install session. Not exported: only the system, through our PendingIntent, gets here. */
public class InstallReceiver extends BroadcastReceiver {
    @Override
    public void onReceive(Context context, Intent intent) {
        Updater.result(context, intent);
    }
}
