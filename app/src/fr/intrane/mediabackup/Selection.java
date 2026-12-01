package fr.intrane.mediabackup;

import java.util.*;

/**
 * What the user chose to upload: for each folder "*" (everything), years "2025" and months
 * "2025-03". A folder or year includes what is added to it later. There are no exclusions.
 * Nothing chosen means nothing is uploaded. No Android here: app/test runs it.
 */
final class Selection {
    static final String ALL = "*";
    static final int MAX_PERIODS = 600; // it travels in every status message

    /** ON: chosen itself. COVERED: by its year or folder. PARTIAL: something inside is chosen. */
    enum Mark { OFF, PARTIAL, ON, COVERED }

    private final TreeMap<String, TreeSet<String>> byPath = new TreeMap<>();

    static boolean validPeriod(String p) { return p.equals(ALL) || p.matches("20\\d\\d(-(0[1-9]|1[0-2]))?"); }

    /** Narrower periods are dropped when a wider one is chosen. Rejects anything malformed. */
    static Selection of(Map<String, ? extends Collection<String>> in) {
        Selection s = new Selection();
        int n = 0;
        for (Map.Entry<String, ? extends Collection<String>> e : in.entrySet()) {
            for (String p : e.getValue()) {
                if (!validPeriod(p)) throw new IllegalArgumentException("bad period: " + p);
                if (++n > MAX_PERIODS) throw new IllegalArgumentException("too many periods");
                s.set(e.getKey(), p, true);
            }
        }
        return s;
    }

    Map<String, List<String>> toMap() {
        Map<String, List<String>> out = new LinkedHashMap<>();
        for (Map.Entry<String, TreeSet<String>> e : byPath.entrySet()) out.put(e.getKey(), new ArrayList<>(e.getValue()));
        return out;
    }

    Selection copy() { return of(toMap()); }

    boolean isEmpty() { return byPath.isEmpty(); }

    Set<String> paths() { return byPath.keySet(); }

    /** month is "yyyy-MM". */
    boolean includes(String path, String month) {
        Set<String> s = byPath.get(path);
        return s != null && (s.contains(ALL) || s.contains(month) || s.contains(month.substring(0, 4)));
    }

    private static boolean inside(String period, String wider) {
        return !period.equals(wider) && (wider.equals(ALL) || period.startsWith(wider + "-"));
    }

    Mark mark(String path, String period) {
        Set<String> s = byPath.get(path);
        if (s == null) return Mark.OFF;
        if (s.contains(period)) return Mark.ON;
        for (String chosen : s) if (inside(period, chosen)) return Mark.COVERED;
        for (String chosen : s) if (inside(chosen, period)) return Mark.PARTIAL;
        return Mark.OFF;
    }

    /** Unticking something covered by a wider choice does nothing: untick that one. */
    void set(String path, String period, boolean on) {
        TreeSet<String> s = byPath.computeIfAbsent(path, k -> new TreeSet<>());
        if (!on) s.remove(period);
        else if (mark(path, period) != Mark.COVERED) {
            s.removeIf(chosen -> inside(chosen, period));
            s.add(period);
        }
        if (s.isEmpty()) byPath.remove(path);
    }

    /** Drops folders that are no longer chosen. True if anything was dropped. */
    boolean retain(Collection<String> paths) { return byPath.keySet().retainAll(paths); }

    String describe() {
        if (byPath.isEmpty()) return "nothing";
        StringBuilder out = new StringBuilder();
        for (Map.Entry<String, TreeSet<String>> e : byPath.entrySet()) {
            if (out.length() > 0) out.append("; ");
            out.append(e.getKey()).append(": ").append(e.getValue().contains(ALL) ? "everything" : String.join(", ", e.getValue()));
        }
        return out.toString();
    }

    /** True when a chosen folder has not been listed yet, so how much it holds is not known. */
    boolean unlisted(Collection<String> listed) { return !listed.containsAll(byPath.keySet()); }

    /** How far the chosen files are. Derived from the last check, so it survives restarts. */
    static final class Plan {
        int files, verified, waiting, toSend, unknown;
        long bytes, toSendBytes;

        void add(Core.Count c) {
            files += c.files;
            bytes += c.bytes;
            verified += c.verifiedFiles;
            waiting += c.pending;
            toSend += c.missing;
            toSendBytes += c.missingBytes;
            unknown += c.indexed + c.unchecked;
        }

        /** True when going from before to this one asks to send something more. */
        boolean addsTo(Plan before) { return toSend > before.toSend || unknown > before.unknown; }
    }

    /** months: for each folder path, its counts by "yyyy-MM". */
    Plan plan(Map<String, ? extends Map<String, Core.Count>> months) {
        Plan p = new Plan();
        for (Map.Entry<String, ? extends Map<String, Core.Count>> folder : months.entrySet())
            for (Map.Entry<String, Core.Count> m : folder.getValue().entrySet())
                if (includes(folder.getKey(), m.getKey())) p.add(m.getValue());
        return p;
    }

    /**
     * Why a remote replacement is not acceptable, or null. revision is the current one, base
     * the one its sender saw: a newer choice made on the phone must not be overwritten.
     */
    static String problem(Selection next, Collection<String> folders, int revision, int base) {
        if (revision != base) return "conflict: the selection is at revision " + revision + ", not " + base;
        for (String path : next.paths()) if (!folders.contains(path)) return "not a chosen folder: " + path;
        return null;
    }
}
