package fr.intrane.mediabackup;

import android.content.Context;
import android.os.Build;
import org.json.JSONArray;
import org.json.JSONException;
import org.json.JSONObject;
import java.util.Map;

/** What the screen, the notification and the hub are shown. */
final class State {
    static final int PROTOCOL = 1;
    private static final int MAX_STATUS = 60000; // one message is limited to 64 KB
    private static final int ALL_MONTHS = Integer.MAX_VALUE;
    static volatile String connection = "not connected", error = "";

    static JSONObject hello(Context c) throws JSONException {
        String version = "?";
        try { version = c.getPackageManager().getPackageInfo(c.getPackageName(), 0).versionName; }
        catch (android.content.pm.PackageManager.NameNotFoundException ignored) { }
        return new JSONObject().put("type", "hello").put("v", PROTOCOL).put("appVersion", version)
                .put("model", Build.MODEL).put("android", Build.VERSION.RELEASE);
    }

    static JSONObject status(Context c) throws JSONException {
        String block = Config.networkBlock(c);
        JSONObject s = new JSONObject().put("type", "status").put("v", PROTOCOL).put("paused", Config.paused(c))
                .put("networkBlock", block == null ? "" : block).put("uploads", Config.uploads(c))
                .put("selection", Config.json(Config.selection(c))).put("selectionRevision", Config.selectionRevision(c)).put("canReadFiles", Config.canReadFiles(c))
                .put("folders", Folders.list(c)).put("foldersRevision", Folders.revision(c)).put("error", error)
                .put("inventory", inventory(Inventory.report, ALL_MONTHS));
        // long histories: first merge old months, then send folder totals only
        for (int months : new int[]{Core.MONTHS_SHOWN, 0}) {
            if (s.toString().getBytes(java.nio.charset.StandardCharsets.UTF_8).length <= MAX_STATUS) break;
            s.put("inventory", inventory(Inventory.report, months));
        }
        return s;
    }

    private static JSONObject inventory(Inventory.Report r, int months) throws JSONException {
        JSONArray folders = new JSONArray();
        for (Inventory.FolderReport f : r.folders) {
            JSONObject o = count(f.summary.total).put("path", f.path).put("namespace", f.label)
                    .put("ignored", f.ignored).put("error", f.error).put("percent", f.percent());
            if (months > 0) {
                JSONArray m = new JSONArray();
                Map<String, Core.Count> shown = months == ALL_MONTHS ? f.summary.months : f.summary.shown();
                for (Map.Entry<String, Core.Count> e : shown.entrySet()) m.put(count(e.getValue()).put("month", e.getKey()));
                o.put("months", m);
            }
            folders.put(o);
        }
        return new JSONObject().put("phase", r.phase).put("error", r.error).put("hashed", r.hashed).put("total", r.total)
                .put("revision", r.revision).put("at", r.at).put("replicas", new JSONObject(r.replicas))
                .put("uploaded", r.uploaded).put("toUpload", r.toUpload).put("quarantined", r.quarantined)
                .put("rejected", r.rejected).put("uploadNote", r.uploadNote)
                .put("current", r.currentName.isEmpty() ? JSONObject.NULL
                        : new JSONObject().put("name", r.currentName).put("sent", r.currentSent).put("size", r.currentSize)).put("folders", folders);
    }

    private static JSONObject count(Core.Count n) throws JSONException {
        JSONObject copies = new JSONObject();
        for (Map.Entry<String, Core.Copy> e : n.copies.entrySet())
            copies.put(e.getKey(), new JSONObject().put("files", e.getValue().files).put("oldestRereadAt", e.getValue().oldest));
        JSONObject o = new JSONObject().put("files", n.files).put("bytes", n.bytes).put("verifiedFiles", n.verifiedFiles)
                .put("verifiedBytes", n.verifiedBytes).put("verifying", n.indexed).put("missing", n.missing)
                .put("unchecked", n.unchecked).put("waitingImport", n.pending).put("uncertainDates", n.uncertainDates).put("percent", n.percent());
        return copies.length() == 0 ? o : o.put("copies", copies);
    }
}
