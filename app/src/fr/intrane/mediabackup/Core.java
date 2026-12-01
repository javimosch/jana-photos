package fr.intrane.mediabackup;

import java.util.*;
import java.util.regex.Matcher;
import java.util.regex.Pattern;

/** The rules with no Android in them, so they can be tested on a desktop (app/test). */
final class Core {
    private static final Set<String> MEDIA = new HashSet<>(Arrays.asList(
            "jpg", "jpeg", "png", "gif", "bmp", "tif", "tiff", "webp", "heic", "mp4", "mov", "avi", "mkv", "wmv", "3gp"));
    private static final Pattern NAME_DATE =
            Pattern.compile("(?<!\\d)(20\\d\\d)([-_]?)(0[1-9]|1[0-2])\\2(0[1-9]|[12]\\d|3[01])(?!\\d)");
    static final int MAX_FOLDERS = 20, MONTHS_SHOWN = 24;
    static final String OLDER = "older";
    static final long UPLOAD_BYTES_PER_SECOND = 2L << 20;

    /** Why uploading should pause, or null. Percent is negative when unknown. */
    static String gentleBlock(int batteryPercent, boolean charging) {
        if (!charging && batteryPercent >= 0 && batteryPercent < 20) return "battery is low";
        return null;
    }

    /** Milliseconds to wait so that bytes sent in elapsed ms stay under the speed limit. */
    static long pace(long bytes, long elapsed) {
        return Math.max(0, Math.min(5000, bytes * 1000 / UPLOAD_BYTES_PER_SECOND - elapsed));
    }

    static boolean isVideo(String path) {
        String e = extension(path);
        return e.equals("mp4") || e.equals("mov") || e.equals("avi") || e.equals("mkv") || e.equals("wmv") || e.equals("3gp");
    }

    static String extension(String name) {
        int dot = name.lastIndexOf('.');
        return dot < 0 ? "" : name.substring(dot + 1).toLowerCase(Locale.ROOT);
    }

    static boolean isMedia(String name) { return MEDIA.contains(extension(name)); }

    /** Cameras write 1904 or 1970 when they do not know the date. */
    static boolean plausible(long taken, long now) { return taken >= 946684800000L && taken <= now + 2 * 86400000L; }

    /** Noon on the day named in the file name, or 0. */
    static long dateFromName(String name, long now) {
        Matcher m = NAME_DATE.matcher(name);
        while (m.find()) {
            Calendar c = new GregorianCalendar();
            c.clear();
            c.setLenient(false);
            c.set(Integer.parseInt(m.group(1)), Integer.parseInt(m.group(3)) - 1, Integer.parseInt(m.group(4)), 12, 0);
            try {
                long t = c.getTimeInMillis();
                if (plausible(t, now)) return t;
            } catch (IllegalArgumentException ignored) { } // 31 February
        }
        return 0;
    }

    static String month(long taken) {
        Calendar c = new GregorianCalendar();
        c.setTimeInMillis(taken);
        return String.format(Locale.ROOT, "%04d-%02d", c.get(Calendar.YEAR), c.get(Calendar.MONTH) + 1);
    }

    /** "alice-phone" owns labels starting "alice-". The gallery groups folders by this prefix. */
    static String prefix(String device) {
        int dash = device.indexOf('-');
        return (dash < 0 ? device : device.substring(0, dash)) + "-";
    }

    static String suggestLabel(String path, String prefix) {
        String last = path.substring(path.lastIndexOf('/') + 1).toLowerCase(Locale.ROOT)
                .replaceAll("[^a-z0-9]+", "-").replaceAll("^-+|-+$", "");
        String label = prefix + (last.isEmpty() ? "folder" : last);
        return label.length() > 64 ? label.substring(0, 64) : label;
    }

    /**
     * Why a folder list is not acceptable, or null. Paths are canonical and relative to
     * shared storage. An empty prefix means the device name is not known yet.
     */
    static String folderProblem(List<String> paths, List<String> labels, String prefix) {
        if (paths.size() > MAX_FOLDERS) return "too many folders (" + MAX_FOLDERS + " at most)";
        for (int i = 0; i < paths.size(); i++) {
            String label = labels.get(i);
            if (!label.matches("[a-z0-9][a-z0-9-]{0,63}")) return "bad label: " + label;
            if (!label.startsWith(prefix)) return "label must start with " + prefix + ": " + label;
            for (int j = 0; j < i; j++) {
                if (labels.get(j).equals(label)) return "label used twice: " + label;
                // overlap would count (and later clean) the same files twice
                String a = paths.get(i).toLowerCase(Locale.ROOT) + "/", b = paths.get(j).toLowerCase(Locale.ROOT) + "/";
                if (a.startsWith(b) || b.startsWith(a)) return "folders overlap: " + paths.get(j) + " and " + paths.get(i);
            }
        }
        return null;
    }

    /**
     * When to ask again while the server side is still working on some files: often
     * at first, then less often while nothing changes, to spare battery and mobile
     * data. Any change in what is waiting starts over.
     */
    static final class FollowUp {
        static final long SLOW_AFTER = 45 * 60 * 1000L;
        private String last = "";
        private long since;

        /** Seconds until the next check, or 0 when nothing is waiting. */
        long delay(int forGallery, int forServer, int forSecondCopy, long now) {
            if (forGallery + forServer + forSecondCopy == 0) { last = ""; return 0; }
            String is = forGallery + "," + forServer + "," + forSecondCopy;
            if (!is.equals(last)) { last = is; since = now; }
            long quiet = now - since;
            if (quiet < 15 * 60 * 1000L) return 3 * 60;
            if (quiet < SLOW_AFTER) return 5 * 60;
            return quiet < 3 * 3600 * 1000L ? 15 * 60 : 60 * 60;
        }

        /** Has the same set been waiting for longer than this normally takes? */
        boolean slow(long now) { return !last.isEmpty() && now - since >= SLOW_AFTER; }
    }

    /**
     * When to scan after Android reports that photos or videos changed. Waits for a
     * quiet moment (a burst of shots, a camera still writing), never waits for ever,
     * and does not scan more than once a minute however chatty the changes are.
     */
    static final class NewMedia {
        static final long QUIET = 20 * 1000L, LONGEST = 2 * 60 * 1000L, BETWEEN = 60 * 1000L;
        private long first = -1, fired = -BETWEEN;

        /** A change at now: how long from now the scan should start. Replaces any earlier plan. */
        long change(long now) {
            if (first < 0) first = now;
            long at = Math.min(now + QUIET, first + LONGEST);
            return Math.max(0, Math.max(at, fired + BETWEEN) - now);
        }

        void scanning(long now) { first = -1; fired = now; }
    }

    /** Android 11 and newer grant photo access as "all files"; older versions ask a permission. */
    static boolean allFilesAccess(int sdk) { return sdk >= 30; }

    /** What the app detected, for the person and whoever helps them. */
    static String androidSummary(String release, int sdk) {
        return "Android " + release + " (detected) · photo access: "
                + (allFilesAccess(sdk) ? "“All files access” setting" : "storage permission");
    }

    /** What the hub last said about one file. UNCHECKED: not asked, or not hashed yet. */
    enum Backup { UNCHECKED, UNKNOWN, INDEXED, VERIFIED, BROKEN, PENDING, REMOVED }

    static Backup backup(String s) {
        switch (s) {
            case "unknown": return Backup.UNKNOWN;
            case "indexed": return Backup.INDEXED;
            case "verified": return Backup.VERIFIED;
            case "broken": return Backup.BROKEN;
            case "pending": return Backup.PENDING;
            case "removed": return Backup.REMOVED; // erased from the backups on purpose: never uploaded
            default: return Backup.UNCHECKED;
        }
    }

    /** Backed-up files that another disk also held when it last reread them. */
    static final class Copy {
        int files;
        long oldest = Long.MAX_VALUE; // the oldest of those rereads, unix seconds

        void add(int n, long at) { files += n; oldest = Math.min(oldest, at); }
    }

    static final class Count {
        int files, verifiedFiles, indexed, missing, unchecked, pending, uncertainDates;
        long bytes, verifiedBytes, missingBytes; // missing: what an upload would send

        final TreeMap<String, Copy> copies = new TreeMap<>(); // by replica name

        /** at: replica name to when its copy of this file was reread; 0 or absent is no copy. */
        void add(long size, Backup state, boolean uncertain, Map<String, Long> at) {
            add(size, state, uncertain);
            if (state != Backup.VERIFIED) return; // "also" needs the gallery's copy first
            for (Map.Entry<String, Long> e : at.entrySet())
                if (e.getValue() > 0) copies.computeIfAbsent(e.getKey(), k -> new Copy()).add(1, e.getValue());
        }

        void add(long size, Backup state, boolean uncertain) {
            files++;
            bytes += size;
            if (uncertain) uncertainDates++;
            if (state == Backup.VERIFIED) { verifiedFiles++; verifiedBytes += size; }
            else if (state == Backup.INDEXED) indexed++;
            else if (state == Backup.UNCHECKED) unchecked++;
            else if (state == Backup.PENDING) pending++; // on the server, not yet in the gallery: not backed up
            else { missing++; missingBytes += size; } // unknown to the server, or its copy is damaged
        }

        /** Rounded down: 100 means every file is verified. */
        int percent() {
            if (files == 0) return 0;
            if (verifiedFiles == files) return 100;
            return (int) Math.min(99, verifiedBytes * 100 / Math.max(1, bytes));
        }
    }

    static final class Summary {
        final Count total = new Count();
        final TreeMap<String, Count> months = new TreeMap<>(Collections.reverseOrder());

        void add(String month, long size, Backup state, boolean uncertain) {
            add(month, size, state, uncertain, Collections.<String, Long>emptyMap());
        }

        void add(String month, long size, Backup state, boolean uncertain, Map<String, Long> copies) {
            total.add(size, state, uncertain, copies);
            months.computeIfAbsent(month, k -> new Count()).add(size, state, uncertain, copies);
        }

        /** Newest first; months beyond the limit are merged, so a status message stays small. */
        LinkedHashMap<String, Count> shown() {
            LinkedHashMap<String, Count> out = new LinkedHashMap<>();
            Count older = null;
            for (Map.Entry<String, Count> e : months.entrySet()) {
                if (out.size() < MONTHS_SHOWN) { out.put(e.getKey(), e.getValue()); continue; }
                if (older == null) older = new Count();
                Count c = e.getValue();
                older.files += c.files; older.bytes += c.bytes;
                older.verifiedFiles += c.verifiedFiles; older.verifiedBytes += c.verifiedBytes;
                older.missingBytes += c.missingBytes;
                older.indexed += c.indexed; older.missing += c.missing; older.unchecked += c.unchecked;
                older.pending += c.pending;
                older.uncertainDates += c.uncertainDates;
                for (Map.Entry<String, Copy> x : c.copies.entrySet())
                    older.copies.computeIfAbsent(x.getKey(), k -> new Copy()).add(x.getValue().files, x.getValue().oldest);
            }
            if (older != null) out.put(OLDER, older);
            return out;
        }
    }
}
