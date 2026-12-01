package fr.intrane.mediabackup;

import android.content.Context;
import java.util.HashSet;
import java.util.Set;

/** What "Delete now" was confirmed for on this phone. The server cannot add to it. */
final class PurgeConsent {
    static synchronized Set<String> all(Context c) {
        return new HashSet<>(Config.prefs(c).getStringSet("purgeConfirmed", new HashSet<String>()));
    }

    static synchronized void change(Context c, Iterable<String> shas, boolean add) {
        Set<String> s = all(c);
        for (String x : shas) if (add) s.add(x); else s.remove(x);
        Config.prefs(c).edit().putStringSet("purgeConfirmed", s).commit();
    }
}
