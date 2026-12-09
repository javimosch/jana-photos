package fr.intrane.mediabackup;

import android.app.Activity;
import android.app.PendingIntent;
import android.content.ContentResolver;
import android.content.Context;
import android.os.Bundle;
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

    // ---- The phone's Trash view: what Android holds, restore, delete for good

    static final class Item {
        final Uri uri;
        final String name;
        final long size, expires; // expires: unix seconds, 0 if unknown
        final boolean video, mine; // mine: this app moved it there, after checking the backups
        Item(Uri uri, String name, long size, long expires, boolean video, boolean mine) {
            this.uri = uri; this.name = name; this.size = size; this.expires = expires; this.video = video; this.mine = mine;
        }
    }

    /** What Android's Trash holds (images and videos). Off the main thread. */
    static List<Item> list(Context c) {
        List<Item> out = new ArrayList<>();
        Set<String> mine = Config.prefs(c).getStringSet("trashedHere", new HashSet<>());
        Bundle q = new Bundle();
        q.putInt(MediaStore.QUERY_ARG_MATCH_TRASHED, MediaStore.MATCH_ONLY);
        q.putString(android.content.ContentResolver.QUERY_ARG_SQL_SELECTION, MediaStore.Files.FileColumns.MEDIA_TYPE + " IN (?,?)");
        q.putStringArray(android.content.ContentResolver.QUERY_ARG_SQL_SELECTION_ARGS, new String[]{
                Integer.toString(MediaStore.Files.FileColumns.MEDIA_TYPE_IMAGE), Integer.toString(MediaStore.Files.FileColumns.MEDIA_TYPE_VIDEO)});
        q.putString(android.content.ContentResolver.QUERY_ARG_SQL_SORT_ORDER, MediaStore.MediaColumns.DATE_EXPIRES + " ASC");
        try (Cursor cur = c.getContentResolver().query(MediaStore.Files.getContentUri(MediaStore.VOLUME_EXTERNAL),
                new String[]{MediaStore.MediaColumns._ID, MediaStore.MediaColumns.DISPLAY_NAME, MediaStore.MediaColumns.SIZE,
                        MediaStore.Files.FileColumns.MEDIA_TYPE, MediaStore.MediaColumns.VOLUME_NAME, MediaStore.MediaColumns.DATE_EXPIRES},
                q, null)) {
            while (cur != null && cur.moveToNext()) {
                int type = cur.getInt(3);
                Uri u = mediaUri(type, cur.getString(4), cur.getLong(0));
                if (u == null) continue;
                String name = cur.getString(1);
                if (name != null && name.startsWith(".trashed-")) name = name.replaceFirst("^\\.trashed-\\d+-", "");
                out.add(new Item(u, name == null ? "?" : name, cur.getLong(2), cur.getLong(5),
                        type == MediaStore.Files.FileColumns.MEDIA_TYPE_VIDEO, mine.contains(Long.toString(android.content.ContentUris.parseId(u)))));
            }
        }
        return out;
    }

    /** Remembers what this app moved to the Trash, so "delete all of mine" knows it was backed up. */
    static void remember(Context c, List<Uri> uris) {
        Set<String> all = new HashSet<>(Config.prefs(c).getStringSet("trashedHere", new HashSet<>()));
        for (Uri u : uris) all.add(Long.toString(android.content.ContentUris.parseId(u)));
        Config.prefs(c).edit().putStringSet("trashedHere", all).apply();
    }

    /** Takes out of the memory what is no longer in the Trash. */
    static void forget(Context c, Collection<Item> stillThere) {
        Set<String> keep = new HashSet<>();
        for (Item i : stillThere) if (i.mine) keep.add(Long.toString(android.content.ContentUris.parseId(i.uri)));
        Config.prefs(c).edit().putStringSet("trashedHere", keep).apply();
    }

    /** Android asks the person itself before it brings the files back. */
    static void restore(Activity a, List<Uri> uris) throws IntentSender.SendIntentException {
        PendingIntent pi = MediaStore.createTrashRequest(a.getContentResolver(), uris, false);
        a.startIntentSenderForResult(pi.getIntentSender(), REQUEST, null, 0, 0, 0);
    }

    /** Deletes for good, from this phone only, after Android asks the person itself. */
    static void deleteForGood(Activity a, List<Uri> uris) throws IntentSender.SendIntentException {
        PendingIntent pi = MediaStore.createDeleteRequest(a.getContentResolver(), uris);
        a.startIntentSenderForResult(pi.getIntentSender(), REQUEST, null, 0, 0, 0);
    }
}
