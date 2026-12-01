package fr.intrane.mediabackup;

import android.content.Context;
import java.util.Collections;
import java.util.HashSet;
import java.util.List;
import java.util.Set;

/** Contents to keep on the phone, by sha256, and the history of changes. Stored on the phone only. */
final class Favorites {
    private static int revision;

    static synchronized Set<String> all(Context c) {
        // a copy: the set Android returns must not be changed
        return new HashSet<>(Config.prefs(c).getStringSet("favorites", new HashSet<String>()));
    }

    static synchronized List<FavoriteLog.Entry> history(Context c) {
        return FavoriteLog.read(Config.prefs(c).getString("favoriteLog", ""));
    }

    /** Returns what really changed. */
    static synchronized Set<String> set(Context c, Iterable<String> shas, boolean keep, FavoriteLog.Where where) {
        Set<String> s = all(c), changed = FavoriteLog.changed(s, shas, keep);
        if (changed.isEmpty()) return Collections.emptySet();
        if (keep) s.addAll(changed); else s.removeAll(changed);
        // one commit, so the history cannot disagree with the favorites. Written at once:
        // a favorite lost in a crash would be proposed for removal later
        String log = FavoriteLog.append(Config.prefs(c).getString("favoriteLog", ""),
                new FavoriteLog.Entry(System.currentTimeMillis(), keep, where, changed));
        Config.prefs(c).edit().putStringSet("favorites", s).putString("favoriteLog", log).commit();
        revision++;
        return changed;
    }

    static synchronized int revision() { return revision; }
}
