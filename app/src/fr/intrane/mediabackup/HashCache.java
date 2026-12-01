package fr.intrane.mediabackup;

import android.content.ContentValues;
import android.content.Context;
import android.database.Cursor;
import android.database.sqlite.SQLiteDatabase;
import android.database.sqlite.SQLiteOpenHelper;
import java.util.HashSet;
import java.util.Set;

/** Hash and capture date per file, valid while size and modification time are unchanged. */
final class HashCache extends SQLiteOpenHelper {
    static final class Entry {
        final String sha, source;
        final long taken;
        Entry(String sha, long taken, String source) { this.sha = sha; this.taken = taken; this.source = source; }
    }

    HashCache(Context c) { super(c, "hashes.db", null, 1); }

    @Override public void onCreate(SQLiteDatabase db) {
        db.execSQL("CREATE TABLE h (path TEXT PRIMARY KEY, size INTEGER, mtime INTEGER, sha TEXT, taken INTEGER, source TEXT)");
    }

    @Override public void onUpgrade(SQLiteDatabase db, int from, int to) {
        db.execSQL("DROP TABLE h");
        onCreate(db);
    }

    Entry get(String path, long size, long mtime) {
        try (Cursor c = getReadableDatabase().rawQuery("SELECT sha, taken, source FROM h WHERE path=? AND size=? AND mtime=?",
                new String[]{path, String.valueOf(size), String.valueOf(mtime)})) {
            return c.moveToFirst() ? new Entry(c.getString(0), c.getLong(1), c.getString(2)) : null;
        }
    }

    void put(String path, long size, long mtime, Entry e) {
        ContentValues v = new ContentValues();
        v.put("path", path); v.put("size", size); v.put("mtime", mtime);
        v.put("sha", e.sha); v.put("taken", e.taken); v.put("source", e.source);
        getWritableDatabase().replaceOrThrow("h", null, v);
    }

    /** Forgets files that a complete scan no longer found. */
    void keepOnly(Set<String> paths) {
        Set<String> gone = new HashSet<>();
        try (Cursor c = getReadableDatabase().rawQuery("SELECT path FROM h", null)) {
            while (c.moveToNext()) if (!paths.contains(c.getString(0))) gone.add(c.getString(0));
        }
        SQLiteDatabase db = getWritableDatabase();
        db.beginTransaction();
        try {
            for (String p : gone) db.delete("h", "path=?", new String[]{p});
            db.setTransactionSuccessful();
        } finally { db.endTransaction(); }
    }
}
