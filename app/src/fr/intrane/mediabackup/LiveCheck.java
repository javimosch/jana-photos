package fr.intrane.mediabackup;

import java.util.*;

/**
 * Reading the answers of "Check this file now". Pure Java. It reports what was seen
 * just now; it never says that a file is safe to delete.
 */
final class LiveCheck {
    static final String FOUND = "found", MISSING = "missing", DIFFERENT = "different", UNKNOWN = "unknown";

    enum Phone { CHECKING, SAME, CHANGED, UNREADABLE }

    static final class Answer {
        final String status, detail;
        final long at; // unix seconds, 0 when the question never got an answer
        Answer(String status, String detail, long at) {
            boolean known = FOUND.equals(status) || MISSING.equals(status) || DIFFERENT.equals(status);
            this.status = known ? status : UNKNOWN;
            this.detail = detail;
            this.at = at;
        }
    }

    /** The gallery's disk first, then the others the hub reports on, by name. */
    static List<String> disks(Collection<String> reported) {
        TreeSet<String> others = new TreeSet<>(reported);
        others.remove(Cleanup.galleryDisk);
        List<String> out = new ArrayList<>(Collections.singletonList(Cleanup.galleryDisk));
        out.addAll(others);
        return out;
    }

    /** true only if the phone file is unchanged and the gallery disk and another one both said found. */
    static boolean onTwoDisks(Phone phone, Map<String, Answer> answers) {
        if (phone != Phone.SAME) return false;
        boolean gallery = false, other = false;
        for (Map.Entry<String, Answer> e : answers.entrySet()) {
            if (e.getValue() == null) continue;
            if (e.getValue().status.equals(DIFFERENT)) return false;
            if (!e.getValue().status.equals(FOUND)) continue;
            if (e.getKey().equals(Cleanup.galleryDisk)) gallery = true; else other = true;
        }
        return gallery && other;
    }

    // ---- what is shown, in everyday words

    enum Tone { PENDING, GOOD, ONE, WARN, BAD } // ONE: all there is to check is there, and it is one copy

    static final class Summary {
        final Tone tone;
        final String title, body;
        Summary(Tone tone, String title, String body) { this.tone = tone; this.title = title; this.body = body; }
    }

    static final class Row {
        final Tone tone;
        final String name, state;
        Row(Tone tone, String name, String state) { this.tone = tone; this.name = name; this.state = state; }
    }

    private static final String NO_CHECK = "there is no live check for this disk"; // the hub's words
    static final String OFF = "backup is off";

    /**
     * oneDiskOnly: the file is saved once and there is no other disk to check. When the
     * server's copy is found, that is the whole answer, not a failed check. It never
     * turns a problem, or a disk that should have answered, into this.
     */
    static Summary summary(Phone phone, Map<String, Answer> answers, boolean full, boolean waiting, boolean oneDiskOnly) {
        Summary s = summary(phone, answers, full, waiting);
        Answer server = answers.get(Cleanup.galleryDisk);
        if (!oneDiskOnly || waiting || phone != Phone.SAME || s.tone != Tone.WARN && s.tone != Tone.GOOD
                || answers.size() != 1 || server == null || !server.status.equals(FOUND)) return s;
        return new Summary(Tone.ONE, "Saved on server · one copy", "No second copy is confirmed. Keep this on your phone.");
    }

    /** True when the app knows of no disk but the server's, for a file it shows as saved once. */
    static boolean oneDiskOnly(Cleanup.Why why, List<String> disks) {
        return Cleanup.savedOnce(why) && disks.equals(Collections.singletonList(Cleanup.galleryDisk));
    }

    /** waiting: some disk or the phone has not answered yet. */
    static Summary summary(Phone phone, Map<String, Answer> answers, boolean full, boolean waiting) {
        if (phone == Phone.CHANGED) return new Summary(Tone.WARN, "This file has changed",
                "It is no longer the same as the one that was backed up. Keep it on your phone.");
        if (phone == Phone.UNREADABLE) return new Summary(Tone.WARN, "Couldn’t open this file",
                "It could not be read on this phone, so it could not be compared. Keep it.");
        boolean missing = false;
        for (Answer a : answers.values()) {
            if (a == null) continue;
            if (a.status.equals(DIFFERENT)) return new Summary(Tone.BAD, "A copy doesn’t match",
                    "Keep this on your phone and tell whoever looks after the backups.");
            missing |= a.status.equals(MISSING);
        }
        if (waiting) return new Summary(Tone.PENDING, "Checking your copies…",
                full ? "Opening each copy. Videos can take a few minutes, so keep this open." : "This usually takes less than a minute.");
        if (onTwoDisks(phone, answers)) return full
                ? new Summary(Tone.GOOD, "Your backup is healthy", "We opened two backup copies just now. Both match this phone.")
                : new Summary(Tone.GOOD, "Your backup looks good",
                        "Two backup copies are there, with the right size. To open and compare them, tap Check thoroughly.");
        if (missing) return new Summary(Tone.WARN, "Not fully backed up",
                "We couldn’t find two backup copies. Keep this on your phone.");
        Answer gallery = answers.get(Cleanup.galleryDisk);
        return new Summary(Tone.WARN, "Couldn’t confirm your backup", (gallery != null && OFF.equals(gallery.detail)
                ? "Backup is turned off on this phone." : "We couldn’t check two copies right now. Try again later.")
                + " Keep this on your phone for now.");
    }

    /** One line per place, the phone first. Places that cannot be checked at all are left to the details. */
    static List<Row> rows(Phone phone, List<String> disks, Map<String, Answer> answers, boolean full, boolean waiting) {
        return rows(phone, disks, answers, full, waiting, Collections.emptySet());
    }

    /** notSent: disks that are not sent this kind of file. "Not there" is then expected, and said so. */
    static List<Row> rows(Phone phone, List<String> disks, Map<String, Answer> answers, boolean full, boolean waiting,
                          Set<String> notSent) {
        List<Row> out = new ArrayList<>();
        out.add(phone == Phone.CHECKING ? new Row(Tone.PENDING, "This phone", "Checking…")
                : phone == Phone.SAME ? new Row(Tone.GOOD, "This phone", "Original is here")
                : new Row(Tone.WARN, "This phone", phone == Phone.CHANGED ? "File has changed" : "Couldn’t open"));
        int drives = 0;
        boolean pending = false;
        for (String disk : disks) {
            boolean gallery = disk.equals(Cleanup.galleryDisk);
            Answer a = answers.get(disk);
            if (a == null) {
                if (!waiting) continue;
                if (!gallery && (pending || drives > 0)) continue; // do not announce places that may not be checkable
                pending |= !gallery;
            } else if (a.status.equals(UNKNOWN) && NO_CHECK.equals(a.detail)) continue;
            String name = gallery ? "Server" : a == null || ++drives == 1 ? "Backup drive" : "Backup drive " + drives;
            out.add(a == null ? new Row(Tone.PENDING, name, "Checking…")
                    : a.status.equals(FOUND) ? new Row(Tone.GOOD, name, full ? "Copy matches" : "Copy found")
                    : a.status.equals(MISSING) ? new Row(Tone.WARN, name, notSent.contains(disk) ? "Doesn’t keep videos" : "No copy found")
                    : a.status.equals(DIFFERENT) ? new Row(Tone.BAD, name, "Copy doesn’t match")
                    : new Row(Tone.WARN, name, "Couldn’t check"));
        }
        return out;
    }

    /** The disks' own names and the server's words, for whoever looks after the backups. */
    static String details(List<String> disks, Map<String, Answer> answers) {
        StringBuilder s = new StringBuilder();
        for (String disk : disks) {
            Answer a = answers.get(disk);
            s.append(s.length() == 0 ? "" : "\n").append(disk).append(": ")
                    .append(a == null ? "not answered yet" : a.status + " (" + a.detail + ")");
        }
        return s.toString();
    }
}
