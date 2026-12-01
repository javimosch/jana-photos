package fr.intrane.mediabackup;

import java.util.*;

/**
 * What happened to the favorites, so a change can be explained and taken back. Pure
 * Java. One line per change: time TAB +|- TAB where TAB sha,sha,...
 */
final class FavoriteLog {
    static final int KEEP = 500;

    enum Where { EXAMINE, VIEWER, CLEAR_MONTH, UNDO }

    static final class Entry {
        final long at;
        final boolean added;
        final Where where;
        final List<String> shas;
        Entry(long at, boolean added, Where where, Collection<String> shas) {
            this.at = at; this.added = added; this.where = where;
            this.shas = Collections.unmodifiableList(new ArrayList<>(shas));
        }
    }

    /** What would really change: asking to keep a favorite again, say, is not a change. */
    static Set<String> changed(Set<String> favorites, Iterable<String> shas, boolean keep) {
        Set<String> out = new LinkedHashSet<>();
        for (String s : shas) if (s != null && favorites.contains(s) != keep) out.add(s);
        return out;
    }

    static String append(String log, Entry e) {
        StringBuilder line = new StringBuilder().append(e.at).append('\t').append(e.added ? '+' : '-').append('\t')
                .append(e.where.name()).append('\t').append(String.join(",", e.shas));
        List<String> lines = new ArrayList<>();
        for (String l : log.split("\n")) if (!l.isEmpty()) lines.add(l);
        lines.add(line.toString());
        return String.join("\n", lines.subList(Math.max(0, lines.size() - KEEP), lines.size()));
    }

    /** Newest first. A line that cannot be read is skipped, not guessed at. */
    static List<Entry> read(String log) {
        List<Entry> out = new ArrayList<>();
        for (String l : log.split("\n")) {
            String[] p = l.split("\t", -1);
            if (p.length != 4 || !(p[1].equals("+") || p[1].equals("-")) || p[3].isEmpty()) continue;
            try { out.add(new Entry(Long.parseLong(p[0]), p[1].equals("+"), Where.valueOf(p[2]), Arrays.asList(p[3].split(",")))); }
            catch (IllegalArgumentException ignored) { } // also a bad number
        }
        Collections.reverse(out);
        return out;
    }

    /**
     * The removals that can still be taken back: they add up while the offer is on
     * screen, so unticking several in a row can all be undone at once.
     */
    static final class Undo {
        private final Set<String> removed = new LinkedHashSet<>();

        void after(boolean added, Collection<String> shas) {
            if (added) removed.removeAll(shas); else removed.addAll(shas);
        }

        int count() { return removed.size(); }

        /** The favorites to put back; the offer ends. */
        List<String> take() {
            List<String> out = new ArrayList<>(removed);
            removed.clear();
            return out;
        }
    }
}
