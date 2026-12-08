package fr.intrane.mediabackup;

import java.io.*;
import java.security.MessageDigest;
import java.security.NoSuchAlgorithmException;
import java.util.*;

/**
 * Permanent removal, seen from the phone. THE ONLY CLASS THAT DELETES A PHONE FILE
 * (test.sh enforces it). Pure Java.
 *
 * A file goes only if all of this is true: somebody confirmed it on this phone, the
 * server says this phone may delete it (for the phone that asked: the gallery's copy
 * was reread and stays for the waiting days; for any other: the disks are done), it
 * is not a favorite, and read again just before, it still has that size and content.
 */
final class Purge {
    static final class Disk {
        final String disk, state, detail;
        Disk(String disk, String state, String detail) { this.disk = disk; this.state = state; this.detail = detail; }
    }

    static final class Item {
        final String sha, name;
        final long size;
        final boolean cancellable, phoneReady, phoneDone, galleryOk, video;
        final long erasableFrom; // unix seconds: from then the backup disks may be erased
        final List<Disk> disks;
        Item(String sha, long size, String name, boolean video, boolean cancellable, boolean phoneReady, boolean phoneDone, boolean galleryOk,
             long erasableFrom, List<Disk> disks) {
            this.sha = sha; this.size = size; this.name = name; this.video = video; this.cancellable = cancellable;
            this.phoneReady = phoneReady; this.phoneDone = phoneDone; this.galleryOk = galleryOk;
            this.erasableFrom = erasableFrom; this.disks = disks;
        }
        /** Something is still to happen on the servers. */
        boolean pending() {
            if (cancellable) return true;
            for (Disk d : disks) if (!d.state.equals("done") && !d.state.equals("not covered")) return true;
            return false;
        }
    }

    static final class State {
        boolean canDelete;
        long graceSeconds; // how long the backups are left untouched
        final List<String> disks = new ArrayList<>(), waiting = new ArrayList<>();
        final List<Item> items = new ArrayList<>();
        Set<String> shas() {
            Set<String> s = new HashSet<>();
            for (Item i : items) s.add(i.sha);
            return s;
        }
    }

    /** A file of the phone, as the last finished check saw it. */
    static final class Local {
        final String path, sha;
        final long size;
        Local(String path, String sha, long size) { this.path = path; this.sha = sha; this.size = size; }
    }

    /** What could happen on this phone now. */
    static final class Phone {
        final List<Local> confirmed = new ArrayList<>(); // asked for on this phone: delete now
        final List<Local> toAsk = new ArrayList<>();     // somebody else asked: this phone must be asked
        final List<Local> favorites = new ArrayList<>(); // never deleted
    }

    static Phone phone(State state, Collection<Local> files, Set<String> confirmedHere, Set<String> favorites) {
        Map<String, Item> ready = new HashMap<>();
        for (Item i : state.items) if (i.phoneReady && !i.phoneDone) ready.put(i.sha, i);
        Phone out = new Phone();
        for (Local f : files) {
            Item i = f.sha == null ? null : ready.get(f.sha);
            if (i == null || f.size != i.size) continue;
            if (favorites.contains(f.sha)) out.favorites.add(f);
            else if (confirmedHere.contains(f.sha)) out.confirmed.add(f);
            else out.toAsk.add(f);
        }
        return out;
    }

    /** Confirmations with no removal on the server's record. */
    static List<String> stale(Set<String> confirmed, State state) {
        List<String> out = new ArrayList<>(confirmed);
        out.removeAll(state.shas());
        Collections.sort(out);
        return out;
    }

    /** Confirmations with nothing left to do: this phone may delete, and has no such file. */
    static List<String> spent(State state, Collection<Local> files, Set<String> confirmed) {
        Set<String> here = new HashSet<>();
        for (Local f : files) if (f.sha != null) here.add(f.sha);
        List<String> out = new ArrayList<>();
        for (Item i : state.items) if (i.phoneReady && confirmed.contains(i.sha) && !here.contains(i.sha)) out.add(i.sha);
        return out;
    }

    enum Result { DELETED, GONE, CHANGED, FAILED }

    /** Reads the file again and deletes it only if it is still exactly that content. */
    static Result eraseIfSame(File file, String sha, long size) {
        Result r = checkSame(file, sha, size);
        if (r != Result.DELETED) return r;
        return file.delete() ? Result.DELETED : Result.FAILED;
    }

    /**
     * Reads the file again; DELETED here means "still exactly that content, may go".
     * Deletes nothing: the cleanup's Trash (PhoneTrash) uses it before asking Android.
     */
    static Result checkSame(File file, String sha, long size) {
        if (!file.exists()) return Result.GONE;
        if (!file.isFile() || file.length() != size) return Result.CHANGED;
        long changedAt = file.lastModified();
        try {
            if (!file.getCanonicalFile().getName().equals(file.getName())) return Result.CHANGED; // a link
            MessageDigest d = MessageDigest.getInstance("SHA-256");
            long read = 0;
            try (InputStream in = new FileInputStream(file)) {
                byte[] b = new byte[256 * 1024];
                for (int n = in.read(b); n >= 0; n = in.read(b)) {
                    d.update(b, 0, n);
                    read += n;
                }
            }
            StringBuilder hex = new StringBuilder();
            for (byte x : d.digest()) hex.append(String.format("%02x", x & 0xff));
            if (read != size || !hex.toString().equals(sha)) return Result.CHANGED;
        } catch (IOException | NoSuchAlgorithmException e) {
            return Result.FAILED;
        }
        if (file.length() != size || file.lastModified() != changedAt) return Result.CHANGED;
        return Result.DELETED;
    }

    static final class Outcome {
        int deleted, changed, failed;
        final List<String> removed = new ArrayList<>(); // paths now absent
        final Set<String> finished = new TreeSet<>();   // contents with no known copy left here
    }

    /** known: every file of the phone, to tell whether a content has other copies left. */
    static Outcome erase(List<Local> chosen, Collection<Local> known) {
        Outcome out = new Outcome();
        Set<String> gone = new HashSet<>();
        for (Local f : chosen) {
            Result r = eraseIfSame(new File(f.path), f.sha, f.size);
            if (r == Result.DELETED) out.deleted++;
            else if (r == Result.CHANGED) out.changed++;
            else if (r == Result.FAILED) out.failed++;
            if (r == Result.DELETED || r == Result.GONE) {
                gone.add(f.path);
                out.removed.add(f.path);
                out.finished.add(f.sha);
            }
        }
        for (Local f : known) if (f.sha != null && !gone.contains(f.path) && new File(f.path).exists()) out.finished.remove(f.sha);
        return out;
    }

    // ---- words

    static String place(String disk) {
        return disk.equals("inbox") ? "upload inbox" : disk.equals(Cleanup.galleryDisk) ? "server" : disk;
    }

    /** One text per item being removed. date: item.erasableFrom as the phone writes dates. */
    static String progress(Item i, String date) {
        StringBuilder done = new StringBuilder(), left = new StringBuilder(), bad = new StringBuilder(), out = new StringBuilder();
        for (Disk d : i.disks) {
            StringBuilder to = d.state.equals("done") ? done : d.state.equals("problem") ? bad : d.state.equals("not covered") ? out : left;
            to.append(to.length() == 0 ? "" : ", ").append(place(d.disk));
        }
        if (i.cancellable) return "In the backups until at least " + date + ". Can still be brought back."
                + (i.phoneDone ? "\nDeleted from this phone." : "")
                + (i.galleryOk ? "" : "\nServer copy not confirmed yet: phones keep theirs.");
        StringBuilder s = new StringBuilder();
        if (bad.length() > 0) s.append("Problem: ").append(bad).append(". Needs a look.");
        else if (!i.pending()) s.append(i.phoneDone ? "Erased from the backups and deleted from this phone." : "Erased from the backups.");
        else s.append("Due to be erased").append(done.length() > 0 ? " · done: " + done : "").append(" · waiting: ").append(left);
        if (out.length() > 0) s.append("\nNot checked: ").append(out).append(" may still hold a copy.");
        return s.toString();
    }

    /** What is still being deleted; what can still be kept comes first, the nearest deadline at the top. */
    static List<Item> queue(State state) {
        List<Item> out = new ArrayList<>();
        for (Item i : state.items) if (i.pending()) out.add(i);
        out.sort((a, b) -> a.cancellable != b.cancellable ? (a.cancellable ? -1 : 1)
                : a.erasableFrom != b.erasableFrom ? Long.compare(a.erasableFrom, b.erasableFrom) : a.name.compareTo(b.name));
        return out;
    }

    /** The title of the folded section. */
    static String queueTitle(boolean open, int count) {
        return (open ? "▾  " : "▸  ") + count + " being deleted";
    }

    /** The short line beside a picture in the queue. */
    static String shortLine(Item i, String date) {
        if (i.cancellable) return "Can be kept until " + date;
        for (Disk d : i.disks) if (d.state.equals("problem")) return "Too late to keep · needs a look";
        return "Too late to keep · being erased";
    }

    static String days(long seconds) {
        if (seconds >= 2 * 86400) return (seconds / 86400) + " days";
        if (seconds >= 7200) return (seconds / 3600) + " hours";
        return Math.max(1, seconds / 60) + " minutes";
    }

    static String confirmText(int count, String size, String wait, List<String> disks, List<String> waiting, int onPhone,
                              int favorites, boolean whatsapp) {
        List<String> places = new ArrayList<>();
        for (String d : disks) places.add(place(d));
        StringBuilder s = new StringBuilder(count == 1 ? "1 item" : count + " items").append(", ").append(size).append('.');
        if (onPhone > 0) s.append("\n\nOn this phone: ").append(onPhone == 1 ? "1 file is" : onPhone + " files are")
                .append(" deleted right away, once the server copy is checked. They don’t come back to the phone by themselves.");
        if (favorites > 0) s.append("\n\n").append(favorites == 1 ? "1 favorite stays" : favorites + " favorites stay").append(" on this phone.");
        s.append("\n\nIn the backups: kept for ").append(wait).append(". Until then it can be brought back. After that it is erased for good from: ")
                .append(String.join(", ", places)).append('.');
        if (!waiting.isEmpty()) s.append("\n\nNot connected: ").append(String.join(", ", waiting)).append(" may keep a copy.");
        if (whatsapp) s.append("\n\nWhatsApp may no longer be able to show what is deleted from this phone.");
        s.append("\n\nOther phones keep their copies for now. None of them uploads it again.");
        return s.toString();
    }
}
