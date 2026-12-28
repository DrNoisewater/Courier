package io.github.drnoisewater.courier;

import android.content.Context;
import android.database.Cursor;
import android.net.Uri;
import android.os.FileUtils;
import android.os.Handler;
import android.os.Looper;
import android.provider.OpenableColumns;
import android.widget.Toast;

import java.io.File;
import java.io.FileOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.io.OutputStream;
import java.util.List;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;

import static java.nio.charset.StandardCharsets.UTF_8;

/** Copies files picked or shared on the phone into dataDir/shared, where the core picks them up. */
final class Shares {
    // Static, so a copy carries on if the activity is closed.
    private static final ExecutorService worker = Executors.newSingleThreadExecutor();
    private static final Handler main = new Handler(Looper.getMainLooper());

    /** Friend the copied files are for ("" = ask), or null when the page has nothing to hear. Main thread only. */
    static String ready;

    private static int copying; // main thread only

    static boolean busy() {
        return copying > 0;
    }

    static void copy(Context context, List<Uri> uris, String friendKey) {
        Context app = context.getApplicationContext();
        toast(app, "Getting files ready…");
        copying++;
        worker.execute(() -> {
            try {
                copyAll(app, uris, friendKey);
            } finally {
                main.post(() -> {
                    copying--;
                    Updater.proceedSoon(app, 3000);
                });
            }
        });
    }

    private static void copyAll(Context app, List<Uri> uris, String friendKey) {
        File dir = new File(app.getFilesDir(), "courier/shared");
        dir.mkdirs();
        empty(dir);
        int copied = 0, failed = 0;
        for (Uri uri : uris) {
            File part = new File(dir, ".part");
            try {
                if (!allowed(app, uri)) throw new IOException("not allowed");
                try (InputStream in = app.getContentResolver().openInputStream(uri);
                     OutputStream out = new FileOutputStream(part)) {
                    FileUtils.copy(in, out); // InputStream.transferTo needs Android 13
                }
                if (!part.renameTo(free(dir, name(app, uri)))) throw new IOException("rename failed");
                copied++;
            } catch (IOException | RuntimeException e) { // providers throw all sorts
                boolean full = dir.getUsableSpace() < 10_000_000 || String.valueOf(e.getMessage()).contains("ENOSPC");
                part.delete();
                if (full) {
                    empty(dir);
                    toast(app, "Not enough free space on the phone to send these files.");
                    return;
                }
                failed++;
            }
        }
        if (failed > 0) {
            toast(app, failed == 1 ? "Couldn't read one of the files." : "Couldn't read " + failed + " of the files.");
        }
        if (copied > 0) {
            main.post(() -> {
                ready = friendKey;
                MainActivity.deliverShared();
            });
        }
    }

    // Only other apps' content: a file:// or our own authority could make us send our own private files.
    private static boolean allowed(Context context, Uri uri) {
        String authority = uri.getAuthority();
        if (!"content".equals(uri.getScheme()) || authority == null) return false;
        authority = authority.substring(authority.lastIndexOf('@') + 1);
        String own = context.getPackageName();
        return !authority.equals(own) && !authority.startsWith(own + ".");
    }

    private static String name(Context context, Uri uri) {
        String name = null;
        try (Cursor c = context.getContentResolver().query(uri, new String[]{OpenableColumns.DISPLAY_NAME}, null, null, null)) {
            if (c != null && c.moveToFirst()) name = c.getString(0);
        } catch (RuntimeException e) {
            // fall back to the URI
        }
        if (name == null) name = uri.getLastPathSegment();
        if (name == null) name = "file";
        // No separators, and no leading dot: that marks a half-copied file.
        name = name.replaceAll("[/\\\\\\p{Cntrl}]", "_").replaceFirst("^\\.+", "");
        if (name.isEmpty()) return "file";
        // File systems cap names at 255 bytes; shorten the middle so the extension survives.
        int dot = name.lastIndexOf('.');
        String ext = dot > 0 && name.length() - dot <= 16 ? name.substring(dot) : "";
        String base = name.substring(0, name.length() - ext.length());
        while ((base + ext).getBytes(UTF_8).length > 240) {
            base = base.substring(0, base.offsetByCodePoints(base.length(), -1));
        }
        return base + ext;
    }

    private static File free(File dir, String name) {
        int dot = name.lastIndexOf('.');
        String base = dot > 0 ? name.substring(0, dot) : name;
        String ext = dot > 0 ? name.substring(dot) : "";
        File file = new File(dir, name);
        for (int i = 1; file.exists(); i++) file = new File(dir, base + " (" + i + ")" + ext);
        return file;
    }

    private static void empty(File dir) {
        File[] files = dir.listFiles();
        if (files != null) for (File f : files) f.delete();
    }

    private static void toast(Context context, String text) {
        main.post(() -> Toast.makeText(context, text, Toast.LENGTH_LONG).show());
    }
}
