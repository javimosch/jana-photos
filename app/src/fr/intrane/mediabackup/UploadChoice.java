package fr.intrane.mediabackup;

import android.app.Activity;
import android.app.AlertDialog;
import android.widget.Toast;
import java.io.IOException;
import java.util.HashMap;
import java.util.Map;

/**
 * Changing what is uploaded, for both views. There is no daily limit, so starting
 * something on mobile data is asked about first. redraw puts the boxes back.
 */
final class UploadChoice {
    static Map<String, Map<String, Core.Count>> months(Inventory.Report r) {
        Map<String, Map<String, Core.Count>> out = new HashMap<>();
        for (Inventory.FolderReport f : r.folders) out.put(f.path, f.summary.months);
        return out;
    }

    static void uploads(Activity a, boolean on, Runnable redraw) {
        Selection chosen = Config.selection(a);
        Selection.Plan plan = chosen.plan(months(Inventory.report));
        Runnable apply = () -> {
            Config.prefs(a).edit().putBoolean("uploads", on).apply();
            rescan(a, redraw);
        };
        boolean unlisted = chosen.unlisted(months(Inventory.report).keySet());
        if (on && (unlisted || plan.addsTo(new Selection.Plan()))) confirmMobile(a, plan, unlisted, apply, redraw);
        else apply.run();
    }

    static void choose(Activity a, String path, String period, boolean on, int base, Runnable redraw) {
        Selection before = Config.selection(a), after = before.copy();
        after.set(path, period, on);
        Runnable apply = () -> {
            try { Config.saveSelection(a, after, base); }
            catch (IOException | org.json.JSONException e) { Toast.makeText(a, e.getMessage(), Toast.LENGTH_LONG).show(); }
            rescan(a, redraw);
        };
        Selection.Plan next = after.plan(months(Inventory.report));
        // right after a restart nothing is listed yet: "0 to send" would be a guess, so ask
        boolean unlisted = after.unlisted(months(Inventory.report).keySet());
        if (Config.uploads(a) && on && (unlisted || next.addsTo(before.plan(months(Inventory.report)))))
            confirmMobile(a, next, unlisted, apply, redraw);
        else apply.run();
    }

    private static void rescan(Activity a, Runnable redraw) {
        if (Config.enabled(a)) BackupService.start(a, BackupService.SCAN);
        redraw.run();
    }

    private static void confirmMobile(Activity a, Selection.Plan plan, boolean unlisted, Runnable apply, Runnable redraw) {
        if (!Config.onMobile(a) || !Config.useMobile(a)) { apply.run(); return; }
        String amount = unlisted ? "not known yet, the files have not been checked"
                : plan.toSend + " files, " + android.text.format.Formatter.formatShortFileSize(a, plan.toSendBytes)
                + (plan.unknown > 0 ? ", plus " + plan.unknown + " files not checked yet" : "");
        new AlertDialog.Builder(a).setTitle("Upload over mobile data?")
                .setMessage("To send: " + amount + ". There is no daily limit. New files in what you tick are sent too.")
                .setPositiveButton("Upload", (x, w) -> apply.run())
                .setNegativeButton("Cancel", (x, w) -> redraw.run())
                .setOnCancelListener(x -> redraw.run()).show();
    }
}
