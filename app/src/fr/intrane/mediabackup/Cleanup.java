package fr.intrane.mediabackup;

import java.util.*;

/**
 * The rules of the basic view, with no Android in them (tested by app/test). Nothing
 * here, or in the screens that use it, deletes anything: cleanup is a preview.
 */
final class Cleanup {
    /** The report that rereads the gallery's own disk: it is not a second copy. */
    /** What the hub calls the disk the gallery's media is on; sent with every check. */
    static volatile String galleryDisk = "gallery";

    /** Takes the hub's name for the gallery disk; anything that is not a plain disk name is ignored. */
    static boolean useGalleryDisk(String name) {
        if (name == null || !name.matches("[a-z0-9][a-z0-9-]{0,31}") || name.equals("inbox")) return false;
        galleryDisk = name;
        return true;
    }

    /** Why a file is, or is not, backed up. Only BACKED_UP shows the check mark. */
    enum Why { BACKED_UP, NOT_CHECKED, NOT_UPLOADED, WAITING_GALLERY, VERIFYING, DAMAGED, ONE_COPY, SECOND_UNKNOWN, RECHECKING, REMOVED, ONE_DISK }

    /** Backed up means two copies: the gallery has verified it AND another disk has it. */
    static Why why(Core.Backup state, Map<String, Long> copies, Map<String, Long> reports) {
        switch (state) {
            case UNKNOWN: return Why.NOT_UPLOADED;
            case PENDING: return Why.WAITING_GALLERY;
            case INDEXED: return Why.VERIFYING;
            case BROKEN: return Why.DAMAGED;
            case REMOVED: return Why.REMOVED; // not backed up, so cleanup never suggests it
            case VERIFIED: break;
            default: return Why.NOT_CHECKED;
        }
        if (!secondCopies(copies).isEmpty()) return Why.BACKED_UP;
        for (Map.Entry<String, Long> r : reports.entrySet())
            if (!r.getKey().equals(galleryDisk) && r.getValue() > 0) return Why.ONE_COPY;
        return Why.SECOND_UNKNOWN;
    }

    /** wasVerified: the server had verified this content before, so it is being checked again. */
    static Why why(Core.Backup state, Map<String, Long> copies, Map<String, Long> reports, boolean wasVerified) {
        return state == Core.Backup.INDEXED && wasVerified ? Why.RECHECKING : why(state, copies, reports);
    }

    /**
     * noVideos: disks that are not sent videos. A video that no disk with a report would
     * take is not waiting for anything: it has one backup disk, and stays not backed up.
     */
    static Why why(Core.Backup state, Map<String, Long> copies, Map<String, Long> reports, boolean wasVerified,
                   boolean video, Set<String> noVideos) {
        Why w = why(state, copies, reports, wasVerified);
        if (!video || (w != Why.ONE_COPY && w != Why.SECOND_UNKNOWN)) return w;
        boolean skipped = false;
        for (Map.Entry<String, Long> r : reports.entrySet()) {
            if (r.getKey().equals(galleryDisk)) continue;
            if (noVideos.contains(r.getKey())) skipped = true;
            else if (r.getValue() > 0) return w;
        }
        return skipped ? Why.ONE_DISK : w;
    }

    /** What the screens say for each state that is not "backed up". */
    static String step(Why why) {
        switch (why) {
            case NOT_CHECKED: return "being checked on the phone";
            case NOT_UPLOADED: return "not uploaded yet";
            case WAITING_GALLERY: return "uploaded · adding to the gallery";
            case VERIFYING: return "uploaded · the server is checking its copy";
            case RECHECKING: return "rechecking · the server is checking this copy again";
            case DAMAGED: return "the server's copy has a problem";
            case REMOVED: return "removed from the backups on purpose · not uploaded again";
            case ONE_DISK: return "in the gallery · no second backup disk for videos now · keep it on the phone";
            case ONE_COPY: return "in the gallery · waiting for second-copy confirmation";
            case SECOND_UNKNOWN: return "saved on server · one copy · keep it on the phone";
            default: return "backed up";
        }
    }

    /**
     * The upload succeeded: the server has verified its copy and no second disk reports.
     * It is not "backed up": nothing offers to remove such a file from the phone. With one
     * disk this is as far as a file gets, so nothing is waiting.
     */
    static boolean savedOnce(Why why) { return why == Why.SECOND_UNKNOWN; }

    /** The Backups screen's first line. */
    static String headline(int backedUp, int savedOnce, int total) {
        if (backedUp == 0 && savedOnce > 0) return savedOnce + " of " + total + " saved on server · one copy";
        return backedUp + " of " + total + " backed up";
    }

    /** Beside a month's name: how its files that are not backed up stand. */
    static String monthNote(int notBackedUp, int savedOnce) {
        if (notBackedUp == 0) return "✓ all backed up";
        if (savedOnce == 0) return notBackedUp + " not backed up";
        String saved = savedOnce + " saved on server · one copy";
        return notBackedUp == savedOnce ? saved : (notBackedUp - savedOnce) + " not backed up · " + saved;
    }

    /** Waiting for the server side, with nothing for the person to do. */
    static boolean inProgress(Why why) {
        return why == Why.WAITING_GALLERY || why == Why.VERIFYING || why == Why.RECHECKING
                || why == Why.ONE_COPY;
    }

    /** Disks other than the gallery's that held the file: name to when it was reread. */
    static SortedMap<String, Long> secondCopies(Map<String, Long> copies) {
        SortedMap<String, Long> out = new TreeMap<>();
        for (Map.Entry<String, Long> c : copies.entrySet())
            if (!c.getKey().equals(galleryDisk) && c.getValue() > 0) out.put(c.getKey(), c.getValue());
        return out;
    }

    /** How much of what is on the phone one disk holds, as far as anyone has told us. */
    static final class Disk {
        final String name;
        final boolean gallery;
        boolean known; // false: nothing to say, which is not the same as 0%
        int have, total, reread, rechecking; // reread: gallery files also reread from its disk
        int notKept; // videos on the phone, for a disk that is not sent them: not in total
        boolean skipsVideos;
        long oldest, reportAt; // unix seconds; 0: none
        Disk(String name, boolean gallery) { this.name = name; this.gallery = gallery; }

        /** Rounded down: 100 means every file. -1 when unknown. */
        int percent() { return !known || total == 0 ? -1 : (int) (have * 100L / total); }
    }

    /**
     * Every disk the hub reports on, by name. The gallery's share is what the server
     * has verified; the others' is what their report proves. answered is false until
     * a check has finished: before that, files not asked about would look missing.
     */
    static List<Disk> disks(List<Photo> photos, Map<String, Long> reports, boolean answered) {
        return disks(photos, reports, answered, Collections.emptySet());
    }

    static List<Disk> disks(List<Photo> photos, Map<String, Long> reports, boolean answered, Set<String> noVideos) {
        TreeMap<String, Disk> out = new TreeMap<>();
        out.put(galleryDisk, new Disk(galleryDisk, true));
        for (String name : reports.keySet()) out.computeIfAbsent(name, n -> new Disk(n, false));
        for (Disk d : out.values()) {
            Long at = reports.get(d.name);
            d.reportAt = at == null ? 0 : at;
            d.known = answered && (d.gallery || d.reportAt > 0);
            d.total = photos.size();
            d.skipsVideos = !d.gallery && noVideos.contains(d.name);
            for (Photo p : photos) {
                if (d.skipsVideos && p.video()) { // an older copy there still counts for the file, not for the disk's share
                    d.notKept++;
                    d.total--;
                    continue;
                }
                Long read = p.copies.get(d.name);
                boolean proven = read != null && read > 0;
                if (d.gallery) {
                    if (p.why == Why.BACKED_UP || p.why == Why.ONE_COPY || p.why == Why.SECOND_UNKNOWN) d.have++;
                    if (p.why == Why.RECHECKING) d.rechecking++; // not counted as held until confirmed
                    if (proven) d.reread++;
                } else if (proven) d.have++;
                if (proven && (d.oldest == 0 || read < d.oldest)) d.oldest = read;
            }
        }
        return new ArrayList<>(out.values());
    }

    static String files(int n) { return n + (n == 1 ? " file" : " files"); }

    enum Kind { ALL, PHOTOS, VIDEOS }

    /** The files of one kind. bySize: largest first, otherwise the order given (newest first). */
    static List<Photo> view(List<Photo> photos, Kind kind, boolean bySize) {
        List<Photo> out = new ArrayList<>();
        for (Photo p : photos) if (kind == Kind.ALL || p.video() == (kind == Kind.VIDEOS)) out.add(p);
        if (bySize) out.sort((a, b) -> a.size != b.size ? Long.compare(b.size, a.size) : a.path.compareTo(b.path));
        return out;
    }

    /** One file on the phone, as the last report saw it. */
    static final class Photo {
        final String path, month, sha; // sha is null until the file has been read
        final long size, mtime;
        final boolean uncertainDate;
        final Why why;
        final Map<String, Long> copies;

        Photo(String path, String month, String sha, long size, long mtime, boolean uncertainDate, Why why, Map<String, Long> copies) {
            this.path = path; this.month = month; this.sha = sha; this.size = size; this.mtime = mtime;
            this.uncertainDate = uncertainDate; this.why = why;
            this.copies = Collections.unmodifiableMap(new HashMap<>(copies));
        }

        boolean backedUp() { return why == Why.BACKED_UP; }

        /** Favorites follow the content, so renaming or moving a file keeps it kept. */
        boolean favorite(Set<String> favorites) { return sha != null && favorites.contains(sha); }

        boolean removable(Set<String> favorites) { return backedUp() && sha != null && !favorite(favorites); }

        String name() { return path.substring(path.lastIndexOf('/') + 1); }

        boolean video() { return Core.isVideo(path); }
    }

    static final class Month {
        final String id;
        int files, removable, kept, locked, uncertain; // kept: favorites; locked: not backed up, not a favorite
        long bytes, removableBytes;
        Month(String id) { this.id = id; }
        int staying() { return files - removable; }
    }

    /** Newest month first. */
    static List<Month> months(List<Photo> photos, Set<String> favorites) {
        TreeMap<String, Month> out = new TreeMap<>(Collections.reverseOrder());
        for (Photo p : photos) {
            Month m = out.computeIfAbsent(p.month, Month::new);
            m.files++;
            m.bytes += p.size;
            if (p.favorite(favorites)) m.kept++;
            else if (!p.removable(favorites)) m.locked++;
            else {
                m.removable++;
                m.removableBytes += p.size;
                if (p.uncertainDate) m.uncertain++;
            }
        }
        return new ArrayList<>(out.values());
    }

    /**
     * Whether a month is suggested. The current month never is. onlyOld also waits
     * until the month ended 30 days ago.
     */
    static boolean suggested(Month m, long now, boolean onlyOld) {
        if (m.removable == 0 || !m.id.matches("\\d{4}-\\d\\d") || m.id.compareTo(Core.month(now)) >= 0) return false;
        if (!onlyOld) return true;
        Calendar end = new GregorianCalendar();
        end.clear();
        end.set(Integer.parseInt(m.id.substring(0, 4)), Integer.parseInt(m.id.substring(5)), 1); // first day after it
        return now - end.getTimeInMillis() >= 30L * 86400000L;
    }
}
