package fr.intrane.mediabackup;

import java.util.Locale;

/** What the video controls show. Pure Java. */
final class Playback {
    static final long STUCK_AFTER = 1500;
    private int position = -1;
    private long since;

    /** True when the player says it is playing and the picture has not moved on for a while. */
    boolean waiting(boolean playing, int at, long now) {
        if (!playing || at != position) {
            position = at;
            since = now;
            return false;
        }
        return now - since >= STUCK_AFTER;
    }

    static String clock(int ms) {
        int s = Math.max(0, ms) / 1000;
        return s >= 3600 ? String.format(Locale.US, "%d:%02d:%02d", s / 3600, s / 60 % 60, s % 60)
                : String.format(Locale.US, "%d:%02d", s / 60, s % 60);
    }
}
