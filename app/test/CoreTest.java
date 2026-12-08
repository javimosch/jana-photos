package fr.intrane.mediabackup;

import java.util.*;

/** Plain assertions, no libraries: ./test.sh */
public class CoreTest {
    static void eq(Object want, Object got) {
        if (!Objects.equals(want, got)) throw new AssertionError("want " + want + ", got " + got);
    }
    static List<String> list(String... s) { return Arrays.asList(s); }

    static Selection chosen(String path, String... periods) {
        return Selection.of(Collections.singletonMap(path, list(periods)));
    }

    static void rejected(String... periods) {
        try { chosen("A", periods); throw new AssertionError("accepted " + Arrays.toString(periods)); }
        catch (IllegalArgumentException expected) { }
    }

    private static Cleanup.Photo photo(String month, String sha, long size, Cleanup.Why why) {
        return new Cleanup.Photo("/s/" + sha + ".jpg", month, sha, size, 0, false, why, new HashMap<>());
    }

    private static Map<String, Long> map(Object... kv) {
        Map<String, Long> m = new HashMap<>();
        for (int i = 0; i < kv.length; i += 2) m.put((String) kv[i], ((Number) kv[i + 1]).longValue());
        return m;
    }

    private static void cleanup() {
        // two copies are needed, and the gallery disk's own reread is not the second one
        Map<String, Long> reports = map("spare", 100);
        eq(Cleanup.Why.BACKED_UP, Cleanup.why(Core.Backup.VERIFIED, map("spare", 90), reports));
        eq(Cleanup.Why.ONE_COPY, Cleanup.why(Core.Backup.VERIFIED, map("spare", 0), reports));
        eq(Cleanup.Why.ONE_COPY, Cleanup.why(Core.Backup.VERIFIED, map("gallery", 90), map("gallery", 100, "spare", 100)));
        eq(Cleanup.Why.SECOND_UNKNOWN, Cleanup.why(Core.Backup.VERIFIED, map("gallery", 90), map("gallery", 100)));
        eq(Cleanup.Why.SECOND_UNKNOWN, Cleanup.why(Core.Backup.VERIFIED, map(), map("spare", 0)));
        eq(Cleanup.Why.SECOND_UNKNOWN, Cleanup.why(Core.Backup.VERIFIED, map(), map()));
        // another disk's copy never makes up for the gallery's
        for (Core.Backup state : Core.Backup.values())
            if (state != Core.Backup.VERIFIED)
                eq(false, Cleanup.why(state, map("spare", 90), reports) == Cleanup.Why.BACKED_UP);

        List<Cleanup.Photo> all = new ArrayList<>();
        all.add(photo("2026-10", "a", 10, Cleanup.Why.BACKED_UP));
        all.add(photo("2026-10", "b", 20, Cleanup.Why.BACKED_UP));
        all.add(photo("2026-10", "c", 40, Cleanup.Why.BACKED_UP));
        all.add(photo("2026-10", "d", 80, Cleanup.Why.ONE_COPY));
        all.add(photo("2026-10", null, 160, Cleanup.Why.BACKED_UP)); // unread: never removable
        all.add(photo("2026-10", "e", 320, Cleanup.Why.NOT_UPLOADED));
        all.add(photo("2026-11", "f", 1, Cleanup.Why.BACKED_UP));
        Set<String> favorites = new HashSet<>(Arrays.asList("b", "e", "gone"));
        List<Cleanup.Month> months = Cleanup.months(all, favorites);
        eq("2026-11", months.get(0).id);
        Cleanup.Month october = months.get(1);
        eq(2, october.removable);
        eq(50L, october.removableBytes);
        eq(2, october.kept);
        eq(2, october.locked);
        eq(4, october.staying());
        eq(false, all.get(1).removable(favorites)); // a favorite is never removable
        // the same content twice: one favorite keeps both
        eq(false, photo("2026-10", "b", 20, Cleanup.Why.BACKED_UP).removable(favorites));

        long nov15 = new GregorianCalendar(2026, Calendar.NOVEMBER, 15).getTimeInMillis();
        long dec2 = new GregorianCalendar(2026, Calendar.DECEMBER, 2).getTimeInMillis();
        eq(true, Cleanup.suggested(october, nov15, false));
        eq(false, Cleanup.suggested(october, nov15, true)); // ended 14 days ago
        eq(true, Cleanup.suggested(october, dec2, true));
        eq(false, Cleanup.suggested(months.get(0), nov15, false)); // the current month
        eq(false, Cleanup.suggested(new Cleanup.Month("2026-01"), nov15, false)); // nothing removable
    }

    private static void disks() {
        List<Cleanup.Photo> all = new ArrayList<>();
        Cleanup.Why[] why = {Cleanup.Why.BACKED_UP, Cleanup.Why.ONE_COPY, Cleanup.Why.NOT_UPLOADED};
        for (int i = 0; i < 200; i++)
            all.add(new Cleanup.Photo("/s/" + i, "2026-10", "s" + i, 1, 0, false, i == 0 ? why[1] : i == 1 ? why[2] : why[0],
                    i < 199 ? map("spare", 500 - i) : map()));
        List<Cleanup.Disk> d = Cleanup.disks(all, map("spare", 900, "attic", 0), true);
        eq("attic", d.get(0).name);
        eq("gallery", d.get(1).name); // listed even without a report of its own
        eq("spare", d.get(2).name);
        eq(false, d.get(0).known); // no report is unknown, not 0%
        eq(-1, d.get(0).percent());
        eq(199, d.get(1).have); // what the server verified: all but the one not uploaded
        eq(99, d.get(1).percent());
        eq(0, d.get(1).reread);
        eq(199, d.get(2).have);
        eq(99, d.get(2).percent()); // never 100 with one missing
        eq(302L, d.get(2).oldest);
        // a reread report of the gallery disk adds to its row but does not change its share
        Cleanup.Disk own = Cleanup.disks(all, map("gallery", 900), true).get(0);
        eq(199, own.have);
        for (Cleanup.Disk x : Cleanup.disks(all, map("spare", 900), false)) eq(-1, x.percent()); // still checking
        eq(-1, Cleanup.disks(new ArrayList<>(), map(), true).get(0).percent());
        eq("1 file", Cleanup.files(1));
        eq("2 files", Cleanup.files(2));
    }

    private static void followUp() {
        long min = 60000;
        Core.FollowUp f = new Core.FollowUp();
        eq(0L, f.delay(0, 0, 0, 0));
        eq(180L, f.delay(1, 0, 0, 0)); // just uploaded
        eq(180L, f.delay(1, 0, 0, 14 * min));
        eq(300L, f.delay(1, 0, 0, 15 * min));
        eq(false, f.slow(44 * min));
        eq(900L, f.delay(1, 0, 0, 45 * min));
        eq(true, f.slow(45 * min));
        eq(3600L, f.delay(1, 0, 0, 180 * min));
        eq(180L, f.delay(0, 0, 1, 181 * min)); // it moved on: quick again
        eq(false, f.slow(181 * min));
        eq(0L, f.delay(0, 0, 0, 182 * min));
        eq(false, f.slow(999 * min));
        eq(180L, f.delay(0, 0, 1, 500 * min)); // a later wait starts from the beginning
        // a disk that stays away: how often in a day (battery and data)
        Core.FollowUp stuck = new Core.FollowUp();
        int checks = 0;
        for (long t = 0; t < 24 * 60 * min; checks++) t += stuck.delay(0, 0, 105, t) * 1000;
        eq(true, checks <= 45);

        Map<String, Long> reports = map("spare", 100);
        eq(Cleanup.Why.RECHECKING, Cleanup.why(Core.Backup.INDEXED, map("spare", 90), reports, true));
        // a disk that is not sent videos: a video does not wait for it, and is still not backed up
        Set<String> no = Collections.singleton("spare");
        eq(Cleanup.Why.ONE_DISK, Cleanup.why(Core.Backup.VERIFIED, map(), map("spare", 90, "attic", 0), false, true, no));
        eq(Cleanup.Why.ONE_COPY, Cleanup.why(Core.Backup.VERIFIED, map(), map("spare", 90, "attic", 80), false, true, no));
        eq(Cleanup.Why.ONE_COPY, Cleanup.why(Core.Backup.VERIFIED, map(), map("spare", 90), false, false, no));
        eq(Cleanup.Why.BACKED_UP, Cleanup.why(Core.Backup.VERIFIED, map("spare", 90), map("spare", 90), false, true, no));
        eq(Cleanup.Why.NOT_UPLOADED, Cleanup.why(Core.Backup.UNKNOWN, map(), map("spare", 90), false, true, no));
        eq(false, Cleanup.inProgress(Cleanup.Why.ONE_DISK));
        List<Cleanup.Photo> mixed = Arrays.asList(
                new Cleanup.Photo("/s/a.jpg", "2026-10", "a", 1, 0, false, Cleanup.Why.BACKED_UP, map("spare", 5)),
                new Cleanup.Photo("/s/b.mp4", "2026-10", "b", 1, 0, false, Cleanup.Why.ONE_DISK, map()));
        Cleanup.Disk m1 = Cleanup.disks(mixed, map("spare", 900), true, no).get(1);
        eq(100, m1.percent());
        eq(1, m1.notKept);
        eq(50, Cleanup.disks(mixed, map("spare", 900), true).get(1).percent());
        Map<String, LiveCheck.Answer> gone = new HashMap<>();
        gone.put("spare", new LiveCheck.Answer(LiveCheck.MISSING, "not listed", 1));
        eq(true, LiveCheck.rows(LiveCheck.Phone.SAME, Arrays.asList("gallery", "spare"), gone, false, false, no)
                .stream().anyMatch(x -> x.state.contains("keep videos")));
        eq(Cleanup.Why.VERIFYING, Cleanup.why(Core.Backup.INDEXED, map("spare", 90), reports, false));
        for (Core.Backup state : Core.Backup.values())
            if (state != Core.Backup.INDEXED) eq(Cleanup.why(state, map(), reports), Cleanup.why(state, map(), reports, true));
        // one verified copy is a finished upload, never something cleanup may offer to remove
        Cleanup.Why single = Cleanup.why(Core.Backup.VERIFIED, map("gallery", 90), map("gallery", 100));
        eq(true, Cleanup.savedOnce(single));
        eq(false, Cleanup.inProgress(single));
        eq(false, photo("2026-01", "o", 1, single).removable(new HashSet<>()));
        Cleanup.Month alone = Cleanup.months(Arrays.asList(photo("2026-01", "o", 1, single)), new HashSet<>()).get(0);
        eq(0, alone.removable);
        eq(1, alone.locked);
        eq(false, Cleanup.suggested(alone, System.currentTimeMillis() + 400L * 86400000L, false));
        for (Cleanup.Why w : Cleanup.Why.values()) {
            eq(w == Cleanup.Why.SECOND_UNKNOWN, Cleanup.savedOnce(w));
        }
        eq("4 of 4 saved on server · one copy", Cleanup.headline(0, 4, 4));
        eq("2 of 5 backed up", Cleanup.headline(2, 3, 5));
        eq("0 of 4 backed up", Cleanup.headline(0, 0, 4));
        eq("✓ all backed up", Cleanup.monthNote(0, 0));
        eq("3 not backed up", Cleanup.monthNote(3, 0));
        eq("3 saved on server · one copy", Cleanup.monthNote(3, 3));
        eq("1 not backed up · 2 saved on server · one copy", Cleanup.monthNote(3, 2));
        for (Cleanup.Why w : Cleanup.Why.values()) {
            eq(false, Cleanup.step(w).isEmpty());
            eq(w == Cleanup.Why.BACKED_UP, Cleanup.step(w).equals("backed up"));
        }
        eq(false, Cleanup.inProgress(Cleanup.Why.NOT_UPLOADED));
        eq(false, Cleanup.inProgress(Cleanup.Why.DAMAGED));
        List<Cleanup.Photo> one = new ArrayList<>();
        one.add(photo("2026-10", "r", 1, Cleanup.Why.RECHECKING));
        eq(1, Cleanup.disks(one, reports, true).get(0).rechecking);
        eq(0, Cleanup.disks(one, reports, true).get(0).have);
        eq(false, one.get(0).removable(new HashSet<>()));
    }

    private static void newMedia() {
        long s = 1000;
        Core.NewMedia n = new Core.NewMedia();
        eq(20 * s, n.change(0));
        eq(20 * s, n.change(15 * s)); // another shot: wait for quiet again
        eq(10 * s, n.change(110 * s)); // but never more than two minutes after the first
        eq(0L, n.change(125 * s));
        n.scanning(125 * s);
        eq(60 * s, n.change(125 * s)); // at most one scan a minute
        eq(20 * s, n.change(190 * s));
        // changes every second for ten minutes: scans stay spaced, and keep coming
        Core.NewMedia busy = new Core.NewMedia();
        long planned = -1, last = -1000 * s;
        int scans = 0;
        for (long t = 0; t < 600 * s; t += s) {
            if (planned >= 0 && t >= planned) {
                if (scans == 0) eq(true, t <= 121 * s); // not for ever, although it never goes quiet
                else eq(true, t - last >= 60 * s && t - last <= 181 * s);
                busy.scanning(last = t);
                scans++;
            }
            planned = t + Math.max(1, busy.change(t));
        }
        eq(true, scans >= 3 && scans <= 10);
    }

    private static void favoriteLog() {
        Set<String> have = new HashSet<>(Arrays.asList("a", "b"));
        eq(Arrays.asList("c"), new ArrayList<>(FavoriteLog.changed(have, Arrays.asList("a", "c", null, "c"), true)));
        eq(Arrays.asList("a"), new ArrayList<>(FavoriteLog.changed(have, Arrays.asList("a", "c"), false)));

        String log = FavoriteLog.append("", new FavoriteLog.Entry(1, true, FavoriteLog.Where.EXAMINE, Arrays.asList("a")));
        log = FavoriteLog.append(log, new FavoriteLog.Entry(2, false, FavoriteLog.Where.CLEAR_MONTH, Arrays.asList("a", "b")));
        List<FavoriteLog.Entry> read = FavoriteLog.read(log + "\ngarbage\nx\t+\tVIEWER\ta\n3\t?\tVIEWER\ta\n4\t+\tNOPE\ta\n5\t+\tUNDO\t");
        eq(2, read.size());
        eq(2L, read.get(0).at); // newest first
        eq(false, read.get(0).added);
        eq(FavoriteLog.Where.CLEAR_MONTH, read.get(0).where);
        eq(Arrays.asList("a", "b"), read.get(0).shas);
        eq(0, FavoriteLog.read("").size());
        for (int i = 0; i < FavoriteLog.KEEP + 20; i++)
            log = FavoriteLog.append(log, new FavoriteLog.Entry(100 + i, true, FavoriteLog.Where.VIEWER, Arrays.asList("z")));
        eq(FavoriteLog.KEEP, FavoriteLog.read(log).size());
        eq(100L + FavoriteLog.KEEP + 19, FavoriteLog.read(log).get(0).at);

        FavoriteLog.Undo undo = new FavoriteLog.Undo();
        undo.after(false, Arrays.asList("a"));
        undo.after(false, Arrays.asList("b", "c")); // several in a row come back together
        eq(3, undo.count());
        undo.after(true, Arrays.asList("b")); // put back by hand: nothing left to undo for it
        eq(Arrays.asList("a", "c"), undo.take());
        eq(0, undo.count());
        eq(0, undo.take().size());
    }

    private static void setupLink() {
        String pin = String.join("", Collections.nCopies(16, "ab12")), code = String.join("", Collections.nCopies(8, "0f9c"));
        String good = "janabackups://setup?code=" + code + "&pin=" + pin + "&server=https%3A%2F%2Fgallery.example%3A8443&v=1";
        SetupLink l = SetupLink.parse(good);
        eq("https://gallery.example:8443", l.server);
        eq("gallery.example:8443", l.host);
        eq("ab12 ab12", l.pinEnd());
        eq("92.0.2.1", SetupLink.parse(good.replace("gallery.example%3A8443", "92.0.2.1")).host);
        for (String bad : new String[]{null, "", "https://setup?v=1", good.replace("janabackups", "other"),
                good.replace("//setup", "//other"), good.replace("//setup?", "//setup/x?"), good + "#f",
                good + "&v=1", good + "&extra=1", good.replace("&v=1", ""), good.replace("&v=1", "&v=2"),
                good.replace("https%3A", "http%3A"), good.replace("gallery.example", "me%40evil.example"),
                good.replace("%3A8443", "%3A8443%2Fpath"), good.replace("%3A8443", "%3A8443%3Fx%3D1"),
                good.replace("%3A8443", "%3A99999"), good.replace("gallery.example", "gallery.ex%0Aample"),
                good.replace("gallery.example", "g%D0%B0llery.example"), // a look-alike letter
                good.replace(pin, pin.substring(1)), good.replace(pin, ""), good.replace(code, code + "0"),
                good.replace(code, "zz" + code.substring(2)), good + "&pin", "janabackups://setup",
                good + String.join("", Collections.nCopies(600, "a"))}) {
            try { SetupLink.parse(bad); throw new AssertionError("accepted " + bad); }
            catch (IllegalArgumentException expected) { }
        }
    }

    private static void sortAndCheck() {
        List<Cleanup.Photo> all = new ArrayList<>();
        String[] names = {"a.jpg", "b.MP4", "c.mov", "d.heic", "e.png"};
        long[] sizes = {5, 900, 7, 900, 1};
        for (int i = 0; i < names.length; i++)
            all.add(new Cleanup.Photo("/s/" + names[i], "2026-10", "s" + i, sizes[i], 0, false, Cleanup.Why.BACKED_UP, new HashMap<>()));
        eq("a.jpg,b.MP4,c.mov,d.heic,e.png", names(Cleanup.view(all, Cleanup.Kind.ALL, false)));
        eq("b.MP4,d.heic,c.mov,a.jpg,e.png", names(Cleanup.view(all, Cleanup.Kind.ALL, true)));
        eq("b.MP4,c.mov", names(Cleanup.view(all, Cleanup.Kind.VIDEOS, true)));
        eq("a.jpg,d.heic,e.png", names(Cleanup.view(all, Cleanup.Kind.PHOTOS, false)));
        eq("a.jpg", all.get(0).name()); // the given list is not reordered

        eq(Arrays.asList("gallery", "attic", "spare"), LiveCheck.disks(Arrays.asList("spare", "gallery", "attic")));
        eq(Arrays.asList("gallery"), LiveCheck.disks(new ArrayList<>()));
        LiveCheck.Answer yes = new LiveCheck.Answer("found", "d", 1), no = new LiveCheck.Answer("missing", "d", 1);
        LiveCheck.Answer odd = new LiveCheck.Answer("different", "d", 1), what = new LiveCheck.Answer("safe", "d", 1);
        eq("unknown", what.status); // an unexpected word is never taken as found
        Map<String, LiveCheck.Answer> two = new LinkedHashMap<>();
        two.put("gallery", yes); two.put("attic", what); two.put("spare", yes);
        eq(true, LiveCheck.onTwoDisks(LiveCheck.Phone.SAME, two));
        for (LiveCheck.Phone other : new LiveCheck.Phone[]{LiveCheck.Phone.CHANGED, LiveCheck.Phone.UNREADABLE, LiveCheck.Phone.CHECKING})
            eq(false, LiveCheck.onTwoDisks(other, two));
        for (LiveCheck.Answer bad : new LiveCheck.Answer[]{no, what, null, odd}) {
            two.put("spare", bad);
            eq(false, LiveCheck.onTwoDisks(LiveCheck.Phone.SAME, two));
            two.put("spare", yes); two.put("gallery", bad);
            eq(false, LiveCheck.onTwoDisks(LiveCheck.Phone.SAME, two)); // two others are not enough without the gallery
            two.put("gallery", yes);
        }
        two.put("attic", odd); // one different copy outweighs two good ones
        eq(LiveCheck.Tone.BAD, LiveCheck.summary(LiveCheck.Phone.SAME, two, true, false).tone);
        two.put("attic", new LiveCheck.Answer("unknown", "there is no live check for this disk", 1));
        eq("Your backup looks good", LiveCheck.summary(LiveCheck.Phone.SAME, two, false, false).title);
        eq("Your backup is healthy", LiveCheck.summary(LiveCheck.Phone.SAME, two, true, false).title);
        eq(LiveCheck.Tone.PENDING, LiveCheck.summary(LiveCheck.Phone.SAME, two, true, true).tone);
        List<String> disks = Arrays.asList("gallery", "attic", "spare");
        // the place that can never be checked is left out of what BOB sees, and kept in the details
        eq("This phone=Original is here|Server=Copy found|Backup drive=Copy found",
                rows(LiveCheck.rows(LiveCheck.Phone.SAME, disks, two, false, false)));
        eq(true, LiveCheck.details(disks, two).contains("attic: unknown"));
        eq("This phone=Checking…|Server=Checking…|Backup drive=Checking…",
                rows(LiveCheck.rows(LiveCheck.Phone.CHECKING, disks, new HashMap<>(), false, true)));
        two.put("spare", no);
        eq("Not fully backed up", LiveCheck.summary(LiveCheck.Phone.SAME, two, false, false).title);
        two.put("spare", what);
        eq("Couldn’t confirm your backup", LiveCheck.summary(LiveCheck.Phone.SAME, two, false, false).title);
        // one disk and nothing else to check: say so; anything else keeps its warning
        List<String> alone = LiveCheck.disks(new ArrayList<>());
        eq(true, LiveCheck.oneDiskOnly(Cleanup.Why.SECOND_UNKNOWN, alone));
        eq(false, LiveCheck.oneDiskOnly(Cleanup.Why.SECOND_UNKNOWN, LiveCheck.disks(list("spare")))); // expected, no report
        for (Cleanup.Why w : Cleanup.Why.values()) eq(w == Cleanup.Why.SECOND_UNKNOWN, LiveCheck.oneDiskOnly(w, alone));
        Map<String, LiveCheck.Answer> single = new HashMap<>();
        single.put("gallery", yes);
        for (boolean thoroughly : new boolean[]{false, true}) {
            LiveCheck.Summary s = LiveCheck.summary(LiveCheck.Phone.SAME, single, thoroughly, false, true);
            eq(LiveCheck.Tone.ONE, s.tone);
            eq("Saved on server · one copy", s.title);
            eq("No second copy is confirmed. Keep this on your phone.", s.body);
        }
        eq("Couldn’t confirm your backup", LiveCheck.summary(LiveCheck.Phone.SAME, single, false, false, false).title);
        eq(LiveCheck.Tone.PENDING, LiveCheck.summary(LiveCheck.Phone.SAME, single, false, true, true).tone);
        for (LiveCheck.Phone p : new LiveCheck.Phone[]{LiveCheck.Phone.CHANGED, LiveCheck.Phone.UNREADABLE, LiveCheck.Phone.CHECKING})
            eq(false, LiveCheck.summary(p, single, false, false, true).tone == LiveCheck.Tone.ONE);
        for (LiveCheck.Answer a : new LiveCheck.Answer[]{no, odd, what}) {
            single.put("gallery", a);
            eq(false, LiveCheck.summary(LiveCheck.Phone.SAME, single, false, false, true).tone == LiveCheck.Tone.ONE);
        }
        single.put("gallery", yes);
        single.put("spare", no);
        eq("Not fully backed up", LiveCheck.summary(LiveCheck.Phone.SAME, single, false, false, true).title);
        two.put("gallery", new LiveCheck.Answer("unknown", LiveCheck.OFF, 0));
        eq(true, LiveCheck.summary(LiveCheck.Phone.SAME, two, false, false).body.contains("turned off"));
        // a disk name no screen wording contains, so that showing it would be noticed ("gallery" is a word)
        eq(true, Cleanup.useGalleryDisk("disk-g7"));
        // green only when two copies are confirmed; no wording offers deletion or names a disk
        LiveCheck.Answer[] any = {yes, no, odd, what, null};
        for (LiveCheck.Phone p : LiveCheck.Phone.values())
            for (LiveCheck.Answer a : any) for (LiveCheck.Answer b : any) for (int mode = 0; mode < 4; mode++) {
                Map<String, LiveCheck.Answer> m = new HashMap<>();
                m.put(Cleanup.galleryDisk, a); m.put("spare", b);
                boolean full = mode % 2 == 1, waiting = mode > 1;
                LiveCheck.Summary s = LiveCheck.summary(p, m, full, waiting);
                eq(!waiting && LiveCheck.onTwoDisks(p, m), s.tone == LiveCheck.Tone.GOOD);
                String shown = (s.title + s.body + rows(LiveCheck.rows(p, LiveCheck.disks(list("spare")), m, full, waiting))).toLowerCase(Locale.ROOT);
                for (String word : new String[]{"safe", "delete", "disk-g7", "spare", "hub", "sha"}) eq(false, shown.contains(word));
            }
        eq(true, Cleanup.useGalleryDisk("gallery"));
    }

    private static void trash() {
        Cloud.Feed f = new Cloud.Feed();
        f.want();
        List<Cloud.Item> page = new ArrayList<>();
        for (String id : new String[]{"a", "b", "c", "d", "e"}) page.add(cloudItem(id, "2026-11"));
        // the same content under two people is two items; a second copy under one is the same item
        page.add(new Cloud.Item("a", 1, "2026-11", "", "a2", false, "ALICE", "ALICE"));
        page.add(new Cloud.Item("b", 1, "2026-11", "", "b-copy", false, "BOB", "BOB"));
        f.arrived(f.generation, page, "", 7, "BOB");
        eq(6, f.items.size());
        // taking out and putting back leaves the list as it was
        String before = layout(Cloud.rows(f.items, false));
        List<Cloud.Taken> taken = f.take(Arrays.asList(page.get(3), page.get(0), page.get(1)));
        eq("[2026-11]/cea", layout(Cloud.rows(f.items, false))); // ALICE's "a" stays when BOB's goes
        eq(3, taken.size());
        eq(4, f.total);
        f.putBack(taken);
        eq(before, layout(Cloud.rows(f.items, false)));
        eq(7, f.total);
        eq("[3 in Trash]/abc", layout(Cloud.flat(page.subList(0, 3), "3 in Trash")));
        eq("", layout(Cloud.flat(new ArrayList<>(), "0 in Trash")));

        Cloud.Picks picks = new Cloud.Picks();
        eq(true, picks.toggle(page.get(0)));
        eq(true, picks.toggle(page.get(5)));
        eq(2, picks.size());
        eq(true, picks.toggle(page.get(0)));
        eq(false, picks.has(page.get(0)));
        eq(true, picks.has(page.get(5)));
        picks.clear();
        for (int i = 0; i < Cloud.AT_ONCE; i++) eq(true, picks.toggle(cloudItem("x" + i, "")));
        eq(false, picks.toggle(cloudItem("one-more", "")));
        eq(Cloud.AT_ONCE, picks.size());
        eq(true, picks.toggle(cloudItem("x0", ""))); // unticking always works
        List<Integer> many = new ArrayList<>();
        for (int i = 0; i < 450; i++) many.add(i);
        List<String> sizes = new ArrayList<>();
        for (List<Integer> b : Cloud.batches(many)) sizes.add(b.size() + "@" + b.get(0));
        eq("[200@0, 200@200, 50@400]", sizes.toString());

        eq("It will be hidden from the gallery, for everyone. Nothing is erased, and it can be restored from Trash.",
                Cloud.confirmText(1, 0, 0, ""));
        eq("They will be hidden from the gallery, for everyone. Nothing is erased, and they can be restored from Trash."
                + "\n\n2 are also on this phone and stay there.\n\n1 is listed under ALICE.", Cloud.confirmText(3, 2, 1, "ALICE"));
        eq(true, Cloud.confirmText(1, 1, 1, "BOB").endsWith("The copy on this phone stays.\n\nThis one is listed under BOB."));
    }

    private static String shaOf(String s) {
        try {
            StringBuilder hex = new StringBuilder();
            for (byte x : java.security.MessageDigest.getInstance("SHA-256").digest(s.getBytes("UTF-8"))) hex.append(String.format("%02x", x & 0xff));
            return hex.toString();
        } catch (Exception e) { throw new AssertionError(e); }
    }

    private static Purge.Item removing(String body, boolean cancellable, boolean ready, boolean done, String... states) {
        List<Purge.Disk> disks = new ArrayList<>();
        for (int i = 0; i + 1 < states.length; i += 2) disks.add(new Purge.Disk(states[i], states[i + 1], ""));
        return new Purge.Item(shaOf(body), body.length(), body, false, cancellable, ready, done, true, 100, disks);
    }

    private static java.io.File put(java.io.File dir, String name, String body) throws java.io.IOException {
        java.io.File f = new java.io.File(dir, name);
        java.nio.file.Files.write(f.toPath(), body.getBytes("UTF-8"));
        return f;
    }

    private static void purge() throws java.io.IOException {
        eq(Core.Backup.REMOVED, Core.backup("removed"));
        eq(Cleanup.Why.REMOVED, Cleanup.why(Core.Backup.REMOVED, new HashMap<>(), new HashMap<>()));
        eq(false, Cleanup.inProgress(Cleanup.Why.REMOVED));

        java.io.File dir = java.nio.file.Files.createTempDirectory("purge-phone").toFile();
        // exact content, or nothing happens
        java.io.File f = put(dir, "a.jpg", "junk");
        for (String[] wrong : new String[][]{{"JUNK", "4"}, {"junk", "5"}, {"other", "4"}}) {
            eq(Purge.Result.CHANGED, Purge.eraseIfSame(f, shaOf(wrong[0]), Long.parseLong(wrong[1])));
            eq(true, f.exists());
        }
        java.io.File link = new java.io.File(dir, "link.jpg");
        java.nio.file.Files.createSymbolicLink(link.toPath(), f.toPath());
        eq(Purge.Result.CHANGED, Purge.eraseIfSame(link, shaOf("junk"), 4));
        eq(true, f.exists() && link.exists());
        eq(Purge.Result.CHANGED, Purge.eraseIfSame(dir, shaOf("junk"), dir.length()));
        // the cleanup's check (before Android's Trash) says yes or no and never deletes
        eq(Purge.Result.CHANGED, Purge.checkSame(f, shaOf("JUNK"), 4));
        eq(Purge.Result.CHANGED, Purge.checkSame(link, shaOf("junk"), 4));
        eq(Purge.Result.DELETED, Purge.checkSame(f, shaOf("junk"), 4));
        eq(true, f.exists());
        eq(Purge.Result.DELETED, Purge.eraseIfSame(f, shaOf("junk"), 4));
        eq(false, f.exists());
        eq(Purge.Result.GONE, Purge.eraseIfSame(f, shaOf("junk"), 4));

        // who may go: ready, confirmed here, not a favorite, listed with that size
        Purge.State state = new Purge.State();
        state.items.add(removing("junk", false, true, false));
        state.items.add(removing("theirs", false, true, false));
        state.items.add(removing("loved", false, true, false));
        state.items.add(removing("early", false, false, false));
        state.items.add(removing("done already", false, true, true));
        List<Purge.Local> files = new ArrayList<>();
        for (String body : new String[]{"junk", "theirs", "loved", "early", "done already", "unrelated"})
            files.add(new Purge.Local(put(dir, body + ".jpg", body).getPath(), shaOf(body), body.length()));
        files.add(new Purge.Local(put(dir, "junk-copy.jpg", "junk").getPath(), shaOf("junk"), 4));
        files.add(new Purge.Local(new java.io.File(dir, "unhashed.jpg").getPath(), null, 4));
        Set<String> confirmed = new HashSet<>(Arrays.asList(shaOf("junk"), shaOf("loved"), shaOf("early"), shaOf("done already"), shaOf("unrelated")));
        Purge.Phone here = Purge.phone(state, files, confirmed, new HashSet<>(Collections.singleton(shaOf("loved"))));
        eq("junk.jpg junk-copy.jpg", leaves(here.confirmed));
        eq("theirs.jpg", leaves(here.toAsk));
        eq("loved.jpg", leaves(here.favorites));
        // a confirmation alone, with nothing ready on the server, deletes nothing
        eq("", leaves(Purge.phone(new Purge.State(), files, confirmed, new HashSet<>()).confirmed));

        eq(Arrays.asList(shaOf("unrelated")), Purge.stale(confirmed, state));
        eq(confirmed.size(), Purge.stale(confirmed, new Purge.State()).size());

        state.items.add(removing("nowhere", true, true, false));
        eq(Arrays.asList(shaOf("nowhere")), Purge.spent(state, files, new HashSet<>(Arrays.asList(shaOf("nowhere"), shaOf("junk"), shaOf("early")))));

        // a content is finished only when no known copy is left
        Purge.Outcome one = Purge.erase(here.confirmed.subList(0, 1), files);
        eq(1, one.deleted);
        eq("[]", one.finished.toString()); // its other copy is still there
        Purge.Outcome both = Purge.erase(here.confirmed, files);
        eq(1, both.deleted);
        eq("[" + shaOf("junk") + "]", both.finished.toString());
        eq("done already.jpg early.jpg loved.jpg theirs.jpg unrelated.jpg", String.join(" ", sorted(dir.list((d, n) -> !n.equals("link.jpg")))));
        put(dir, "theirs.jpg", "THEIRS"); // changed since the check
        Purge.Outcome changed = Purge.erase(here.toAsk, files);
        eq(1, changed.changed);
        eq("[]", changed.finished.toString());
        eq(true, new java.io.File(dir, "theirs.jpg").exists());
        for (java.io.File x : dir.listFiles()) x.delete();
        dir.delete();

        // words
        Purge.Item waits = removing("x", true, true, true, "inbox", "waiting", "gallery", "waiting", "attic", "not covered");
        eq("In the backups until at least 5 Dec. Can still be brought back.\nDeleted from this phone.", Purge.progress(waits, "5 Dec"));
        eq(true, waits.pending());
        eq(true, Purge.progress(new Purge.Item(shaOf("y"), 1, "y", true, true, false, false, false, 1, new ArrayList<>()), "d")
                .endsWith("phones keep theirs."));
        eq("Due to be erased · done: upload inbox, server · waiting: spare\nNot checked: attic may still hold a copy.",
                Purge.progress(removing("x", false, false, false, "inbox", "done", "gallery", "done", "spare", "waiting", "attic", "not covered"), ""));
        eq("Problem: spare. Needs a look.", Purge.progress(removing("x", false, false, false, "gallery", "done", "spare", "problem"), ""));
        // the phone being done does not take an item off the queue; only the servers do
        Purge.Item over = removing("x", false, true, true, "inbox", "done", "gallery", "done", "attic", "not covered");
        eq(false, over.pending());
        eq("Erased from the backups and deleted from this phone.\nNot checked: attic may still hold a copy.", Purge.progress(over, ""));
        // the queue: only what is still pending; what can be kept first, nearest deadline on top
        Purge.State queued = new Purge.State();
        long[][] made = {{900, 1}, {0, 0}, {500, 1}, {700, 0}}; // deadline, can still be kept
        for (int n = 0; n < made.length; n++)
            queued.items.add(new Purge.Item(shaOf("q" + n), 1, "q" + n, false, made[n][1] == 1, false, false, true, made[n][0],
                    Arrays.asList(new Purge.Disk("gallery", n == 1 ? "done" : "waiting", ""))));
        StringBuilder order = new StringBuilder();
        for (Purge.Item i : Purge.queue(queued)) order.append(i.name).append(' ');
        eq("q2 q0 q3 ", order.toString()); // q1 is erased: no longer in the queue
        eq("▸  3 being deleted", Purge.queueTitle(false, 3));
        eq("▾  3 being deleted", Purge.queueTitle(true, 3));
        eq("Can be kept until 5 Dec", Purge.shortLine(waits, "5 Dec"));
        eq("Too late to keep · being erased", Purge.shortLine(removing("x", false, false, false, "gallery", "waiting"), "d"));
        eq("Too late to keep · needs a look", Purge.shortLine(removing("x", false, false, false, "spare", "problem"), "d"));
        eq("7 days", Purge.days(7 * 86400));
        eq("3 hours", Purge.days(3 * 3600));
        eq("2 minutes", Purge.days(120));
        String ask = Purge.confirmText(2, "3 MB", "7 days", Arrays.asList("inbox", "gallery", "spare"), Arrays.asList("attic"), 1, 1, true);
        for (String must : new String[]{"2 items, 3 MB", "1 file is deleted right away", "server copy is checked", "don’t come back to the phone",
                "kept for 7 days", "can be brought back", "erased for good from: upload inbox, server, spare", "attic may keep",
                "1 favorite stays", "WhatsApp", "None of them uploads it again"})
            eq(true, ask.contains(must));
        eq(false, Purge.confirmText(1, "1 kB", "7 days", Arrays.asList("gallery"), new ArrayList<>(), 0, 0, false).contains("On this phone"));
    }

    private static String leaves(List<Purge.Local> files) {
        StringBuilder s = new StringBuilder();
        for (Purge.Local f : files) s.append(s.length() == 0 ? "" : " ").append(new java.io.File(f.path).getName());
        return s.toString();
    }

    private static List<String> sorted(String[] names) {
        List<String> out = new ArrayList<>(Arrays.asList(names));
        Collections.sort(out);
        return out;
    }

    private static void playback() {
        eq("0:00", Playback.clock(-5));
        eq("0:34", Playback.clock(34828));
        eq("12:05", Playback.clock(725000));
        eq("1:00:01", Playback.clock(3601000));
        Playback p = new Playback();
        eq(false, p.waiting(true, 0, 1000));
        eq(false, p.waiting(true, 0, 2000));
        eq(true, p.waiting(true, 0, 2500));     // playing, and nothing moved for long enough
        eq(false, p.waiting(true, 400, 2800));  // moving again
        eq(false, p.waiting(false, 400, 9000)); // paused is not waiting
        eq(false, p.waiting(true, 400, 9300));  // nor is the moment after resuming
        eq(true, p.waiting(true, 400, 10500));
    }

    private static Cloud.Item cloudItem(String id, String month) {
        return new Cloud.Item(id, 1, month, "", id, false, "BOB", "BOB");
    }

    private static String layout(List<Object> rows) {
        StringBuilder s = new StringBuilder();
        for (Object r : rows) {
            s.append(s.length() == 0 ? "" : "/");
            if (r instanceof String) s.append('[').append(r).append(']');
            else for (Object i : (List<?>) r) s.append(((Cloud.Item) i).sha);
        }
        return s.toString();
    }

    private static void cloud() {
        eq("scope=mine&kind=all&sort=newest&limit=60", new Cloud.Choice(true, Cleanup.Kind.ALL, false).query(""));
        eq("scope=family&kind=videos&sort=largest&limit=60&cursor=aB_-x", new Cloud.Choice(false, Cleanup.Kind.VIDEOS, true).query("aB_-&x=/"));
        List<Cloud.Item> first = Arrays.asList(cloudItem("a", "2026-11"), cloudItem("b", "2026-11"), cloudItem("c", "2026-11"),
                cloudItem("d", "2026-11"), cloudItem("e", "2026-10"));
        eq("[2026-11]/abc/d/[2026-10]/e", layout(Cloud.rows(first, false)));
        eq("[Largest first]/abc/de", layout(Cloud.rows(first, true)));
        eq("", layout(Cloud.rows(new ArrayList<>(), false)));

        Cloud.Feed f = new Cloud.Feed();
        eq(true, f.want() != null);
        eq(null, f.want()); // one page at a time
        int old = f.generation;
        f.choose(new Cloud.Choice(false, Cleanup.Kind.ALL, false));
        f.arrived(old, first, "x", 5, "BOB"); // the answer to the earlier choice
        f.failed(old, "late");
        eq(0, f.items.size());
        eq(null, f.problem);
        eq(true, f.want().startsWith("scope=family"));
        f.arrived(f.generation, first.subList(0, 3), "n1", 5, "BOB");
        eq(true, f.want().endsWith("&cursor=n1"));
        f.arrived(f.generation, first.subList(2, 5), "", 5, "BOB"); // the library shifted: c comes again
        eq(5, f.items.size());
        eq(true, f.done);
        eq(null, f.want());
        f.choose(f.choice);
        f.want();
        f.failed(f.generation, "no connection");
        eq(null, f.want()); // no hammering after a failure: the user asks again
        f.retry();
        eq(true, f.want() != null);

        try { blocks(); } catch (Exception e) { throw new AssertionError(e); }
    }

    /** A file in memory that records what is asked and can be held back or made to fail. */
    private static final class Server implements Cloud.Parts {
        final byte[] whole;
        final List<Long> asked = Collections.synchronizedList(new ArrayList<>()); // block numbers
        volatile java.util.concurrent.CountDownLatch gate;
        volatile boolean down;
        Server(int size) { whole = new byte[size]; new Random(5).nextBytes(whole); }
        @Override public byte[] get(long from, int length) throws java.io.IOException {
            asked.add(from / Cloud.Blocks.BLOCK);
            java.util.concurrent.CountDownLatch g = gate;
            if (g != null) try { g.await(); } catch (InterruptedException e) { throw new java.io.IOException(e); }
            if (down) throw new java.io.IOException("no connection");
            return Arrays.copyOfRange(whole, (int) from, (int) from + length);
        }
        /** The blocks asked for, once nothing new has been asked for a moment. */
        String settled() throws InterruptedException {
            for (int n = -1; n != asked.size(); ) { n = asked.size(); Thread.sleep(150); }
            List<Long> sorted = new ArrayList<>(asked);
            Collections.sort(sorted);
            return sorted.toString();
        }
    }

    private static String numbers(int from, int to) {
        List<Long> out = new ArrayList<>();
        for (long n = from; n <= to; n++) out.add(n);
        return out.toString();
    }

    private static void blocks() throws Exception {
        final int block = Cloud.Blocks.BLOCK;
        byte[] one = new byte[10];

        // every byte is right wherever the player reads, and memory stays within the limit
        Server any = new Server(block * 30 + 123);
        Cloud.Blocks b = new Cloud.Blocks(any, any.whole.length, 4);
        Random random = new Random(7);
        for (int n = 0; n < 500; n++) {
            int at = random.nextInt(any.whole.length), want = 1 + random.nextInt(3 * block / 2);
            byte[] got = new byte[want + 4];
            int read = b.read(at, got, 4, want);
            eq(true, read > 0 && read <= want);
            eq(true, Arrays.equals(Arrays.copyOfRange(got, 4, 4 + read), Arrays.copyOfRange(any.whole, at, at + read)));
            eq(true, b.held() <= b.limit());
        }
        eq(-1, b.read(any.whole.length, one, 0, 1));
        eq(123, b.read(any.whole.length - 123, new byte[500], 0, 500));
        b.close();

        // it loads the standard distance ahead and then stops: a paused video fetches nothing more
        Server paused = new Server(block * 40);
        b = new Cloud.Blocks(paused, paused.whole.length);
        eq(10, b.read(0, one, 0, 10));
        eq(numbers(0, Cloud.Blocks.AHEAD), paused.settled());
        b.read(5, one, 0, 10);
        eq(numbers(0, Cloud.Blocks.AHEAD), paused.settled());
        // reading on moves the window by as much, and what is ahead is there without asking
        b.read(block, one, 0, 10);
        eq(numbers(0, Cloud.Blocks.AHEAD + 1), paused.settled());
        paused.down = true;
        eq(10, b.read(block * 9L, one, 0, 10));
        paused.settled();
        paused.down = false;
        b.close();

        // a jump to the end, as for a video's index, never asks past the end
        Server jump = new Server(block * 20 + 5);
        b = new Cloud.Blocks(jump, jump.whole.length, 4);
        eq(5, b.read(block * 20L, one, 0, 10));
        eq("[20]", jump.settled());
        b.read(0, one, 0, 10);
        eq("[0, 1, 2, 3, 4, 20]", jump.settled());
        b.close();

        // no connection: the reader is told, nothing is retried by itself, and asking again works
        Server flaky = new Server(block * 20);
        flaky.down = true;
        b = new Cloud.Blocks(flaky, flaky.whole.length, 6);
        try { b.read(0, one, 0, 10); throw new AssertionError("read without a connection"); }
        catch (java.io.IOException expected) { }
        flaky.settled();
        int tried = flaky.asked.size();
        eq(true, tried <= Cloud.Blocks.LOADERS);
        Thread.sleep(300);
        eq(tried, flaky.asked.size());
        flaky.down = false;
        eq(10, b.read(0, one, 0, 10));
        flaky.settled();
        eq(true, flaky.asked.contains(6L)); // loading ahead resumed
        b.close();

        Cloud.Blocks shortPart = new Cloud.Blocks((from, length) -> new byte[length - 1], 100, 3);
        try { shortPart.read(0, one, 0, 10); throw new AssertionError("a short part was accepted"); }
        catch (java.io.IOException expected) { }
        shortPart.close();

        // closing frees a reader at once although the network never answers, and asks nothing more
        Server stuck = new Server(block * 20);
        stuck.gate = new java.util.concurrent.CountDownLatch(1);
        Cloud.Blocks held = new Cloud.Blocks(stuck, stuck.whole.length, 6);
        final String[] outcome = {"still waiting"};
        Thread reader = new Thread(() -> {
            try { held.read(0, new byte[10], 0, 10); outcome[0] = "got bytes"; }
            catch (java.io.IOException e) { outcome[0] = e.getMessage(); }
        });
        reader.start();
        stuck.settled();
        held.close();
        reader.join(2000);
        eq("closed", outcome[0]);
        int underWay = stuck.asked.size();
        eq(true, underWay <= Cloud.Blocks.LOADERS);
        stuck.gate.countDown();
        Thread.sleep(300);
        eq(underWay, stuck.asked.size());
        eq(0, held.held());
        try { held.read(0, one, 0, 10); throw new AssertionError("read after close"); }
        catch (java.io.IOException expected) { }

        // what it is for: with a network faster than the video, a reader stops waiting once ahead
        final byte[] film = new byte[block * 16];
        b = new Cloud.Blocks((from, length) -> {
            try { Thread.sleep(40); } catch (InterruptedException e) { throw new java.io.IOException(e); }
            return Arrays.copyOfRange(film, (int) from, (int) from + length);
        }, film.length, 6);
        b.read(0, one, 0, 10);
        Thread.sleep(400);
        int waited = 0;
        for (int n = 1; n < 16; n++) {
            Thread.sleep(60); // "playing" the previous block
            long start = System.nanoTime();
            b.read((long) n * block, one, 0, 10);
            if (System.nanoTime() - start > 20_000_000) waited++;
        }
        eq(true, waited <= 1);
        b.close();
    }

    private static String rows(List<LiveCheck.Row> rows) {
        StringBuilder s = new StringBuilder();
        for (LiveCheck.Row r : rows) s.append(s.length() == 0 ? "" : "|").append(r.name).append('=').append(r.state);
        return s.toString();
    }

    private static String names(List<Cleanup.Photo> photos) {
        StringBuilder s = new StringBuilder();
        for (Cleanup.Photo p : photos) s.append(s.length() == 0 ? "" : ",").append(p.name());
        return s.toString();
    }

    private static void copies() {
        Core.Summary s = new Core.Summary();
        Map<String, Long> at = new HashMap<>();
        at.put("spare", 500L);
        s.add("2026-10", 1, Core.Backup.VERIFIED, false, at);
        at.put("spare", 300L);
        s.add("2026-09", 1, Core.Backup.VERIFIED, false, at);
        s.add("2026-09", 1, Core.Backup.UNKNOWN, false, at); // not in the gallery: not "also"
        at.put("spare", 0L);
        s.add("2026-09", 1, Core.Backup.VERIFIED, false, at); // not proven there
        eq(2, s.total.copies.get("spare").files);
        eq(300L, s.total.copies.get("spare").oldest);
        eq(1, s.months.get("2026-09").copies.get("spare").files);
        for (int y = 2001; y <= 2030; y++) {
            at.put("spare", 1000L + y);
            s.add(y + "-01", 1, Core.Backup.VERIFIED, false, at);
        }
        eq(32, s.shown().values().stream().mapToInt(c -> c.copies.containsKey("spare") ? c.copies.get("spare").files : 0).sum());
    }

    static void selection() {
        Selection s = new Selection();
        eq(false, s.includes("A", "2026-09")); // nothing ticked: nothing is sent
        eq("nothing", s.describe());
        s.set("A", "2026-09", true);
        eq(true, s.includes("A", "2026-09"));
        eq(false, s.includes("A", "2026-08"));
        eq(false, s.includes("B", "2026-09")); // each folder has its own choice
        eq(Selection.Mark.PARTIAL, s.mark("A", "2026"));
        eq(Selection.Mark.PARTIAL, s.mark("A", "*"));
        eq(Selection.Mark.OFF, s.mark("A", "2025"));
        // a year takes in its months, also ones that have no file yet
        s.set("A", "2025-03", true);
        s.set("A", "2026", true);
        eq(list("2025-03", "2026"), s.toMap().get("A"));
        eq(true, s.includes("A", "2026-12"));
        eq(false, s.includes("A", "2027-01"));
        eq(Selection.Mark.COVERED, s.mark("A", "2026-09"));
        s.set("A", "2026-09", false); // there are no exclusions
        eq(true, s.includes("A", "2026-09"));
        s.set("A", "2026-09", true);
        eq(list("2025-03", "2026"), s.toMap().get("A"));
        s.set("A", "*", true);
        eq(list("*"), s.toMap().get("A"));
        eq(true, s.includes("A", "2031-01"));
        eq("A: everything", s.describe());
        eq(Selection.Mark.COVERED, s.mark("A", "2025"));
        s.set("A", "*", false); // unticking the folder leaves nothing, not the old months
        eq(true, s.isEmpty());

        eq(list("2026"), chosen("A", "2026-01", "2026", "2026-02").toMap().get("A"));
        eq(true, Selection.of(Collections.singletonMap("A", list())).isEmpty());
        for (String bad : list("2026-13", "2026-1", "26", "1999", "all", "", "2026-09-01", "**")) rejected(bad);
        String[] many = new String[Selection.MAX_PERIODS + 1];
        Arrays.fill(many, "2026-01");
        rejected(many);

        Selection two = chosen("A", "2026");
        two.set("B", "2025-01", true);
        Selection copy = two.copy();
        copy.set("A", "2026", false);
        eq(true, two.includes("A", "2026-01"));
        eq(null, Selection.problem(two, list("A", "B"), 4, 4));
        eq("conflict: the selection is at revision 5, not 4", Selection.problem(two, list("A", "B"), 5, 4));
        eq("not a chosen folder: B", Selection.problem(two, list("A"), 4, 4));
        eq(true, two.retain(list("A")));
        eq(false, two.retain(list("A")));
        eq(false, two.includes("B", "2025-01"));

        // totals over the choice: verified and waiting are not sent again
        Core.Summary a = new Core.Summary(), b = new Core.Summary();
        a.add("2026-09", 100, Core.Backup.UNKNOWN, false);
        a.add("2026-09", 20, Core.Backup.BROKEN, false);
        a.add("2026-09", 7, Core.Backup.VERIFIED, false);
        a.add("2026-09", 3, Core.Backup.PENDING, false);
        a.add("2026-08", 50, Core.Backup.UNKNOWN, false);
        b.add("2026-09", 9000, Core.Backup.UNKNOWN, false);
        Map<String, Map<String, Core.Count>> months = new HashMap<>();
        months.put("A", a.months);
        months.put("B", b.months);
        Selection.Plan none = new Selection().plan(months), sep = chosen("A", "2026-09").plan(months);
        eq(0, none.files);
        eq(true, chosen("A", "2026").unlisted(list()));
        eq(false, chosen("A", "2026").unlisted(list("A", "B")));
        eq(false, new Selection().unlisted(list()));
        eq(4, sep.files);
        eq(130L, sep.bytes);
        eq(2, sep.toSend);
        eq(120L, sep.toSendBytes);
        eq(1, sep.verified);
        eq(1, sep.waiting);
        eq(170L, chosen("A", "2026").plan(months).toSendBytes);
        eq(true, sep.addsTo(none));
        eq(false, none.addsTo(sep));
        eq(false, sep.addsTo(sep));
        a.add("2026-07", 1, Core.Backup.UNCHECKED, false); // size to send not known yet: still worth asking
        eq(true, chosen("A", "2026-07").plan(months).addsTo(none));
        // merged old months keep their bytes to send
        Core.Summary old = new Core.Summary();
        for (int y = 2000; y < 2030; y++) old.add(y + "-01", 2, Core.Backup.UNKNOWN, false);
        eq(60L, old.shown().values().stream().mapToLong(c -> c.missingBytes).sum());
    }

    public static void main(String[] args) {
        long now = new GregorianCalendar(2026, 10, 26).getTimeInMillis();
        eq(true, Core.isMedia("A.JPG"));
        eq(false, Core.isMedia("mace.bin"));
        eq(false, Core.isMedia("jpg"));

        eq("gallery", Cleanup.galleryDisk);
        for (String bad : new String[]{null, "", "inbox", "A", "a b", "-a", "a/b"}) eq(false, Cleanup.useGalleryDisk(bad));
        eq("gallery", Cleanup.galleryDisk);
        eq(true, Cleanup.useGalleryDisk("disk-a"));
        eq("disk-a", LiveCheck.disks(list("spare")).get(0));
        eq(true, Cleanup.useGalleryDisk("gallery"));

        for (String n : list("IMG_20260813_192855.jpg", "IMG-20260813-WA0001.jpg", "Screenshot_2026-08-13-10-11.png", "VID20260813.mp4"))
            eq("2026-08", Core.month(Core.dateFromName(n, now)));
        for (String n : list("IMG_20260231_1.jpg", "1786543210123.jpg", "id_120260813.jpg", "20991231.jpg", "2026-0813.jpg", "photo.jpg"))
            eq(0L, Core.dateFromName(n, now));
        eq("2025-01", Core.month(Core.dateFromName("99999999_20250102.jpg", now)));
        eq(false, Core.plausible(0, now));

        eq("alice-", Core.prefix("alice-phone"));
        eq("alice-whatsapp-images", Core.suggestLabel("Android/media/x/WhatsApp Images", "alice-"));
        eq("alice-folder", Core.suggestLabel("Pictures/été/###", "alice-"));

        eq(null, Core.folderProblem(list("DCIM/Camera", "DCIM/CameraOld"), list("alice-camera", "alice-old"), "alice-"));
        for (List<List<String>> bad : Arrays.asList(
                Arrays.asList(list("DCIM", "dcim/Camera"), list("alice-a", "alice-b")),
                Arrays.asList(list("DCIM/Camera", "DCIM"), list("alice-a", "alice-b")),
                Arrays.asList(list("A", "A"), list("alice-a", "alice-b")),
                Arrays.asList(list("A", "B"), list("alice-a", "alice-a")),
                Arrays.asList(list("A"), list("bob-camera")),
                Arrays.asList(list("A"), list("alice-../x"))))
            eq(false, Core.folderProblem(bad.get(0), bad.get(1), "alice-") == null);

        Core.Summary s = new Core.Summary();
        s.add("2026-10", 1_000_000, Core.Backup.VERIFIED, false);
        s.add("2026-10", 1, Core.Backup.INDEXED, false);
        s.add("2026-09", 5, Core.Backup.BROKEN, true);
        s.add("2026-09", 5, Core.backup("surprise"), false);
        eq(99, s.months.get("2026-10").percent()); // never 100 with one file left
        eq(1, s.months.get("2026-09").missing);
        eq(1, s.months.get("2026-09").unchecked);
        eq(1, s.total.uncertainDates);
        eq("2026-10", s.shown().keySet().iterator().next());
        for (int y = 2001; y <= 2030; y++) s.add(y + "-01", 2, Core.Backup.VERIFIED, false);
        eq(Core.MONTHS_SHOWN + 1, s.shown().size());
        eq(34, s.shown().values().stream().mapToInt(c -> c.files).sum());
        eq(null, Core.gentleBlock(80, false));
        eq("battery is low", Core.gentleBlock(19, false));
        eq(null, Core.gentleBlock(5, true));
        eq(250L, Core.pace(512 * 1024, 0));
        eq(0L, Core.pace(512 * 1024, 1000));
        Core.Count waiting = new Core.Count();
        waiting.add(10, Core.backup("pending"), false);
        eq(1, waiting.pending);
        eq(0, waiting.percent()); // on the server is not backed up
        eq(0, waiting.missing);
        selection();
        copies();
        cleanup();
        disks();
        followUp();
        newMedia();
        favoriteLog();
        setupLink();
        sortAndCheck();
        cloud();
        trash();
        try { purge(); } catch (java.io.IOException e) { throw new AssertionError(e); }
        playback();
        eq(false, Core.allFilesAccess(27));
        eq(false, Core.allFilesAccess(29)); // Android 10
        eq(true, Core.allFilesAccess(30)); // Android 11
        eq(true, Core.allFilesAccess(34));
        eq(true, Core.androidSummary("10", 29).contains("Android 10 (detected) · photo access: storage permission"));
        eq(true, Core.androidSummary("11", 30).contains("All files access"));
        System.out.println("CoreTest ok");
    }
}
