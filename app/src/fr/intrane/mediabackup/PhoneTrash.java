package fr.intrane.mediabackup;

import android.app.Activity;
import android.app.PendingIntent;
import android.content.ContentResolver;
import android.content.IntentSender;
import android.database.Cursor;
import android.net.Uri;
import android.os.Build;
import android.provider.MediaStore;
import java.io.File;
import java.util.*;

/**
 * Cleanup's removal: moves backed-up phone files to Android's Trash, where the phone
 * keeps them about 30 days and the Photos/Files app can restore them. Android asks the
 * person once more before it moves anything. Each file is read again first and goes
 * only if it still has the content the backups have. Only HomeActivity calls this
 * (test.sh enforces it).
 */
final class PhoneTrash {
    static final int REQUEST = 4711;

    static final class Plan {
        final List<Uri> uris = new ArrayList<>();
        int changed, unreadable, missing, notFound;

        /** ", 2 left alone: 1 changed, 1 gone" or "" */
        String leftAlone() {
            int n = changed + unreadable + missing + notFound;
            if (n == 0) return "";
            StringBuilder s = new StringBuilder(", " + n + " left alone:");
            if (changed > 0) s.append(" ").append(changed).append(" changed since the check,");
            if (unreadable > 0) s.append(" ").append(unreadable).append(" could not be read,");
            if (missing > 0) s.append(" ").append(missing).append(" already gone,");
            if (notFound > 0) s.append(" ").append(notFound).append(" unknown to Android's media list,");
            return s.substring(0, s.length() - 1);
        }
        long bytes;
    }

    static boolean supported() { return Build.VERSION.SDK_INT >= 30; }

    /** Slow (reads every file): call off the main thread. */
    static Plan plan(Activity a, List<Cleanup.Photo> photos) {
        Plan plan = new Plan();
        ContentResolver cr = a.getContentResolver();
        // every volume (SD cards too); the Trash only takes image, video and audio addresses
        Uri files = MediaStore.Files.getContentUri(MediaStore.VOLUME_EXTERNAL);
        for (Cleanup.Photo p : photos) {
            switch (Purge.checkSame(new File(p.path), p.sha, p.size)) {
                case GONE: plan.missing++; continue;
                case CHANGED: plan.changed++; continue;
                case FAILED: plan.unreadable++; continue;
                default: break;
            }
            try (Cursor c = cr.query(files, new String[]{MediaStore.MediaColumns._ID, MediaStore.Files.FileColumns.MEDIA_TYPE,
                            MediaStore.MediaColumns.VOLUME_NAME},
                    MediaStore.MediaColumns.DATA + "=?", new String[]{p.path}, null)) {
                Uri uri = c != null && c.moveToFirst() ? mediaUri(c.getInt(1), c.getString(2), c.getLong(0)) : null;
                if (uri == null) uri = mediaOnly(scan(a, p.path));
                android.util.Log.i("PhoneTrash", (c != null && c.getCount() > 0 ? "indexed " : "scanned ") + uri);
                if (uri != null) {
                    plan.uris.add(uri);
                    plan.bytes += p.size;
                } else plan.notFound++;
            }
        }
        return plan;
    }

    /** The per-type address the Trash accepts, on the file's own volume; null for other files. */
    static Uri mediaUri(int type, String volume, long id) {
        if (volume == null || volume.isEmpty()) volume = MediaStore.VOLUME_EXTERNAL_PRIMARY;
        Uri base;
        switch (type) {
            case MediaStore.Files.FileColumns.MEDIA_TYPE_IMAGE: base = MediaStore.Images.Media.getContentUri(volume); break;
            case MediaStore.Files.FileColumns.MEDIA_TYPE_VIDEO: base = MediaStore.Video.Media.getContentUri(volume); break;
            case MediaStore.Files.FileColumns.MEDIA_TYPE_AUDIO: base = MediaStore.Audio.Media.getContentUri(volume); break;
            default: return null;
        }
        return android.content.ContentUris.withAppendedId(base, id);
    }

    /** Keeps a scanner answer only if it is an image, video or audio address. */
    private static Uri mediaOnly(Uri u) {
        if (u == null) return null;
        String path = u.getPath();
        return path != null && path.matches(".*/(images|video|audio)/media/\\d+$") ? u : null;
    }

    /** Asks Android's media scanner for the file's entry; null if it has none. */
    private static Uri scan(Activity a, String path) {
        java.util.concurrent.CountDownLatch done = new java.util.concurrent.CountDownLatch(1);
        Uri[] out = new Uri[1];
        android.media.MediaScannerConnection.scanFile(a, new String[]{path}, null, (p, uri) -> { out[0] = uri; done.countDown(); });
        try { done.await(15, java.util.concurrent.TimeUnit.SECONDS); } catch (InterruptedException e) { Thread.currentThread().interrupt(); }
        return out[0];
    }

    /** Shows Android's own "Move to trash?" question; the answer comes to onActivityResult. */
    static void ask(Activity a, Plan plan) throws IntentSender.SendIntentException {
        PendingIntent pi = MediaStore.createTrashRequest(a.getContentResolver(), plan.uris, true);
        a.startIntentSenderForResult(pi.getIntentSender(), REQUEST, null, 0, 0, 0);
    }
}
