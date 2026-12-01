package fr.intrane.mediabackup;

import java.io.IOException;
import java.util.*;

public class OnceTest {
    /** Preferences that can die just before or just after a commit reaches the disk. */
    static final class Disk implements Once.Store {
        final Map<String, Object> saved = new HashMap<>();
        String die = "";
        public String get(String k) { return (String) saved.get(k); }
        public boolean commit(Map<String, Object> puts, Collection<String> removes) {
            if (die.equals("before")) throw new Error("killed");
            if (die.equals("full")) return false;
            saved.putAll(puts);
            removes.forEach(saved::remove);
            if (die.equals("after")) throw new Error("killed");
            return true;
        }
    }

    static int ran;

    /** The folder command: only valid against the revision its sender saw. */
    static Once.Action setFolders(Disk d, int base) {
        return changes -> {
            ran++;
            int now = (Integer) d.saved.getOrDefault("rev", 0);
            if (now != base) throw new IOException("conflict");
            changes.put("rev", base + 1);
        };
    }

    public static void main(String[] args) throws IOException {
        for (String when : new String[]{"before", "after"}) {
            Disk d = new Disk();
            d.die = when;
            try { Once.run(d, "a", setFolders(d, 0)); throw new AssertionError("survived"); }
            catch (Error e) { CoreTest.eq("killed", e.getMessage()); }
            d.die = "";
            ran = 0;
            Once.Ack again = Once.run(d, "a", setFolders(d, 0)); // the hub resends after the restart
            CoreTest.eq(true, again.ok); // the bug: this answered "conflict" for a change that had worked
            CoreTest.eq(when.equals("after"), again.replay);
            CoreTest.eq(when.equals("after") ? 0 : 1, ran);
            CoreTest.eq(1, d.saved.get("rev"));
        }

        Disk d = new Disk();
        d.die = "full";
        try { Once.run(d, "a", setFolders(d, 0)); throw new AssertionError("acked an unsaved change"); }
        catch (IOException expected) { }
        CoreTest.eq(null, d.saved.get("rev"));

        d.die = "";
        Once.Ack bad = Once.run(d, "b", changes -> { changes.put("rev", 99); throw new IOException("half way"); });
        CoreTest.eq(false, bad.ok);
        CoreTest.eq(null, d.saved.get("rev")); // nothing from a rejected command
        Once.Ack same = Once.run(d, "b", changes -> { throw new AssertionError("ran twice"); });
        CoreTest.eq(bad.error, same.error);

        for (int i = 0; i < 150; i++) Once.run(d, "n" + i, changes -> { });
        CoreTest.eq(101, d.saved.size()); // 100 acks and the list of their ids
        System.out.println("OnceTest ok");
    }
}
