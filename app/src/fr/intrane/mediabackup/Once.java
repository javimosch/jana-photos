package fr.intrane.mediabackup;

import java.io.IOException;
import java.util.*;

/**
 * Runs each command once. Its changes and its ack are saved in one commit, so an app
 * killed at any moment has either both (a resend is only answered) or neither (it runs).
 */
final class Once {
    private static final int KEPT = 100;

    interface Store {
        String get(String key);
        /** All or nothing. Values are String, Integer or Boolean. */
        boolean commit(Map<String, Object> puts, Collection<String> removes);
    }

    interface Action {
        /** Puts what must change into changes; throws to reject the command. */
        void apply(Map<String, Object> changes) throws Exception;
    }

    static final class Ack {
        final boolean ok, replay;
        final String error;
        Ack(boolean ok, String error, boolean replay) { this.ok = ok; this.error = error; this.replay = replay; }
    }

    static synchronized Ack run(Store store, String id, Action action) throws IOException {
        String prior = store.get("ack." + id);
        if (prior != null) return new Ack(prior.isEmpty(), prior, true);
        Map<String, Object> changes = new LinkedHashMap<>();
        String error = "";
        try { action.apply(changes); }
        catch (Exception e) {
            changes.clear();
            error = "command rejected: " + e.getMessage();
        }
        changes.put("ack." + id, error);
        String ids = store.get("ackIds");
        List<String> kept = new ArrayList<>(ids == null || ids.isEmpty() ? Collections.<String>emptyList() : Arrays.asList(ids.split(",")));
        kept.add(id);
        List<String> removes = new ArrayList<>();
        while (kept.size() > KEPT) removes.add("ack." + kept.remove(0));
        changes.put("ackIds", String.join(",", kept));
        // not saved means not done: no ack, and the hub sends the command again
        if (!store.commit(changes, removes)) throw new IOException("could not save the command");
        return new Ack(error.isEmpty(), error, false);
    }
}
