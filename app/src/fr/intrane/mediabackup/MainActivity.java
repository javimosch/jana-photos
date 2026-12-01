package fr.intrane.mediabackup;

import android.Manifest;
import android.app.Activity;
import android.app.AlertDialog;
import android.content.Intent;
import android.content.pm.PackageManager;
import android.net.Uri;
import android.os.*;
import android.provider.Settings;
import android.text.InputType;
import android.view.View;
import android.widget.*;
import java.io.IOException;
import java.text.DateFormat;
import java.util.Date;

public class MainActivity extends Activity {
    private final Handler handler = new Handler(Looper.getMainLooper());
    private LinearLayout root;
    private LinearLayout folderList;
    private String shown = "";
    private final java.util.Set<String> expanded = new java.util.HashSet<>();
    private EditText server, token, pin;
    private TextView status;
    private CheckBox uploads;
    private Button toggle;
    private final Runnable tick = new Runnable() {
        @Override public void run() { render(); handler.postDelayed(this, 1000); }
    };

    @Override protected void onCreate(Bundle saved) {
        super.onCreate(saved);
        ScrollView scroll = new ScrollView(this);
        scroll.setFitsSystemWindows(true);
        root = new LinearLayout(this);
        root.setOrientation(LinearLayout.VERTICAL);
        int pad = (int) (16 * getResources().getDisplayMetrics().density);
        root.setPadding(pad, pad, pad, pad);
        scroll.addView(root);

        text("Technical view", 22);
        server = field("Server (https://…)", Config.server(this), InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_VARIATION_URI);
        token = field("Device token", Config.token(this), InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_VARIATION_PASSWORD);
        pin = field("Certificate fingerprint", Config.pin(this), InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_FLAG_NO_SUGGESTIONS);
        check("Back up over Wi-Fi", "wifi", Config.useWifi(this));
        check("Back up over mobile data", "mobile", Config.useMobile(this));
        uploads = new CheckBox(this);
        uploads.setText("Upload what is ticked below (untick to pause)");
        uploads.setChecked(Config.uploads(this));
        // taps only: render() also sets the box
        uploads.setOnClickListener(v -> UploadChoice.uploads(this, uploads.isChecked(), this::redraw));
        root.addView(uploads);
        toggle = button("", v -> toggle());
        button("Allow access to files", v -> askStorage());
        button("Allow background activity", v -> askBattery());
        status = text("", 15);
        button("Add folder", v -> pick(""));
        button("Check again", v -> { if (Config.enabled(this)) BackupService.start(this, BackupService.SCAN); });
        folderList = new LinearLayout(this);
        folderList.setOrientation(LinearLayout.VERTICAL);
        root.addView(folderList);
        setContentView(scroll);
    }

    @Override protected void onResume() {
        super.onResume();
        if (Config.enabled(this)) { // the system may have removed the service; opening the app brings it back
            BackupService.scheduleWatchdog(this);
            BackupService.start(this, BackupService.START);
        }
        handler.post(tick);
    }
    @Override protected void onPause() { handler.removeCallbacks(tick); super.onPause(); }

    private void toggle() {
        if (Config.enabled(this)) {
            Config.prefs(this).edit().putBoolean("enabled", false).apply();
            BackupService.cancelWatchdog(this);
            stopService(new Intent(this, BackupService.class));
        } else {
            String url = server.getText().toString().trim(), key = token.getText().toString().trim();
            String print;
            try { Config.checkedServer(url); print = Config.checkedPin(pin.getText().toString()); }
            catch (IOException e) { Toast.makeText(this, e.getMessage(), Toast.LENGTH_LONG).show(); return; }
            if (key.isEmpty()) { Toast.makeText(this, "token is required", Toast.LENGTH_LONG).show(); return; }
            Config.prefs(this).edit().putString("server", url).putString("token", key).putString("pin", print)
                    .putBoolean("enabled", true).putBoolean("paused", false).apply();
            BackupService.scheduleWatchdog(this);
            BackupService.start(this, BackupService.RECONNECT);
        }
        render();
    }

    private void askStorage() {
        if (Core.allFilesAccess(Build.VERSION.SDK_INT))
            startActivity(new Intent(Settings.ACTION_MANAGE_APP_ALL_FILES_ACCESS_PERMISSION, Uri.parse("package:" + getPackageName())));
        else requestPermissions(new String[]{Manifest.permission.READ_EXTERNAL_STORAGE}, 1);
    }

    private void askBattery() {
        if (getSystemService(PowerManager.class).isIgnoringBatteryOptimizations(getPackageName()))
            Toast.makeText(this, "Already allowed. On Xiaomi also enable Autostart for this app.", Toast.LENGTH_LONG).show();
        else startActivity(new Intent(Settings.ACTION_REQUEST_IGNORE_BATTERY_OPTIMIZATIONS, Uri.parse("package:" + getPackageName())));
    }

    private void render() {
        boolean on = Config.enabled(this);
        toggle.setText(on ? "Turn backup off" : "Turn backup on");
        server.setEnabled(!on);
        token.setEnabled(!on);
        pin.setEnabled(!on);
        StringBuilder s = new StringBuilder("Hub: " + (on ? State.connection : "backup is off")
                + "\nFile access: " + (Config.canReadFiles(this) ? "allowed" : "NOT allowed")
                + "\nUploads: " + (Config.uploads(this) ? "on" : "off"));
        uploads.setChecked(Config.uploads(this));
        if (Config.paused(this)) s.append("\nPaused by the hub");
        Inventory.Report r = Inventory.report;
        s.append("\nCheck: ").append(r.phase.equals("done") ? "finished" : r.phase);
        if (r.phase.equals("done")) {
            int missing = 0;
            for (Inventory.FolderReport f : r.folders) missing += f.summary.total.missing;
            // a finished check at 18% looked like a stuck backup: say what the number means
            if (missing > 0) s.append("\n").append(missing).append(" files are not on the server.");
            describeCopies(s, r);
        }
        if (r.phase.equals("hashing")) s.append(' ').append(r.hashed).append('/').append(r.total);
        if (!r.error.isEmpty()) s.append(" (").append(r.error).append(')');
        describePlan(s, r);
        if (!r.uploadNote.isEmpty()) s.append("\n").append(r.uploadNote);
        if (r.quarantined > 0) s.append("\n").append(r.quarantined).append(" files set aside after arriving wrong");
        if (r.rejected > 0) s.append("\n").append(r.rejected).append(" files refused by the server");
        if (!State.error.isEmpty()) s.append("\nError: ").append(State.error);
        status.setText(s);
        renderFolders(r);
    }

    /** What each other disk held. Dated, because a disk may be away or changed since. */
    private void describeCopies(StringBuilder s, Inventory.Report r) {
        for (java.util.Map.Entry<String, Long> disk : r.replicas.entrySet()) {
            if (disk.getValue() <= 0) {
                s.append("\n").append(disk.getKey()).append(": no report, so its copies are unknown");
                continue;
            }
            int verified = 0, files = 0;
            long oldest = Long.MAX_VALUE;
            for (Inventory.FolderReport f : r.folders) {
                verified += f.summary.total.verifiedFiles;
                Core.Copy c = f.summary.total.copies.get(disk.getKey());
                if (c != null) { files += c.files; oldest = Math.min(oldest, c.oldest); }
            }
            s.append("\n").append(files).append(" of ").append(verified).append(" backed up files also on ").append(disk.getKey());
            if (files > 0) s.append("\n  file reads date from ").append(day(oldest)).append(" or later");
            s.append("\n  disk last looked at ").append(day(disk.getValue()));
        }
    }

    private String day(long seconds) {
        return android.text.format.DateUtils.formatDateTime(this, seconds * 1000, android.text.format.DateUtils.FORMAT_SHOW_DATE
                | android.text.format.DateUtils.FORMAT_SHOW_YEAR | android.text.format.DateUtils.FORMAT_SHOW_TIME);
    }

    /** Totals for the whole choice, so they do not restart with each upload session. */
    private void describePlan(StringBuilder s, Inventory.Report r) {
        Selection selection = Config.selection(this);
        if (selection.isEmpty()) {
            s.append("\n\nNothing is ticked, so nothing will be uploaded.");
            return;
        }
        Selection.Plan p = selection.plan(UploadChoice.months(r));
        long sending = r.currentSize > 0 ? r.currentSent : 0;
        s.append("\n\nTicked: ").append(p.files).append(" files, ").append(size(p.bytes));
        s.append("\nBacked up: ").append(p.verified);
        if (p.waiting > 0) s.append("\nOn the server, not in the gallery yet: ").append(p.waiting);
        s.append("\nLeft to send: ").append(p.toSend).append(" files, ").append(size(Math.max(0, p.toSendBytes - sending)));
        if (p.unknown > 0) s.append("\nStill being checked: ").append(p.unknown);
        if (p.toSend > 0 && Config.onMobile(this)) s.append("\nThis phone is on MOBILE DATA");
        if (r.currentSize > 0)
            s.append("\n\nSending ").append(r.currentName).append("\n").append(size(r.currentSent)).append(" of ")
                    .append(size(r.currentSize)).append(" (").append(r.currentSent * 100 / r.currentSize).append("%)");
    }

    private void redraw() { shown = ""; render(); }

    private void choose(String path, String period, boolean on, int base) {
        UploadChoice.choose(this, path, period, on, base, this::redraw);
    }

    private void renderFolders(Inventory.Report r) {
        // rebuilt only when what it shows changed: rebuilding on every progress step would lose taps
        StringBuilder key = new StringBuilder().append(Folders.revision(this)).append(':').append(Config.selectionRevision(this))
                .append(':').append(expanded);
        for (Inventory.FolderReport f : r.folders) {
            key.append('|').append(f.path).append(f.label).append(f.error).append(f.ignored);
            for (java.util.Map.Entry<String, Core.Count> m : f.summary.months.entrySet()) {
                Core.Count c = m.getValue();
                key.append(m.getKey()).append(c.files).append(',').append(c.verifiedFiles).append(',').append(c.missing)
                        .append(',').append(c.pending).append(',').append(c.indexed);
                for (java.util.Map.Entry<String, Core.Copy> x : c.copies.entrySet()) key.append(x.getKey()).append(x.getValue().files);
                key.append(';');
            }
        }
        if (key.toString().equals(shown)) return;
        shown = key.toString();
        folderList.removeAllViews();
        Selection selection = Config.selection(this);
        int base = Config.selectionRevision(this);
        org.json.JSONArray folders = Folders.list(this);
        for (int i = 0; i < folders.length(); i++) {
            org.json.JSONObject f = folders.optJSONObject(i);
            String path = f.optString("path"), label = f.optString("namespace");
            Inventory.FolderReport found = null;
            for (Inventory.FolderReport x : r.folders) if (x.path.equals(path) && x.label.equals(label)) found = x;
            boolean open = expanded.contains(path);
            StringBuilder t = new StringBuilder("\n" + (open ? "▾ " : "▸ ") + path + "  →  " + label + "\n");
            if (found == null) t.append("not checked yet");
            else {
                t.append(describe(found.summary.total));
                if (!found.error.isEmpty()) t.append("\nINCOMPLETE: totals may miss files");
                if (!found.error.isEmpty()) t.append("\n").append(found.error);
                if (found.ignored > 0) t.append("\n").append(Cleanup.files(found.ignored)).append(" skipped: not a photo or video");
            }
            TextView view = line(t.toString(), 0);
            view.setOnClickListener(v -> flip(path));
            view.setOnLongClickListener(v -> { confirmRemove(path); return true; });
            ProgressBar bar = new ProgressBar(this, null, android.R.attr.progressBarStyleHorizontal);
            bar.setProgress(found == null ? 0 : found.percent());
            folderList.addView(bar);
            tick(selection, base, path, Selection.ALL, "Whole folder, including future files", 0);
            if (!open || found == null) continue;
            // years newest first, each with its months
            java.util.TreeMap<String, java.util.TreeMap<String, Core.Count>> years = new java.util.TreeMap<>(java.util.Collections.reverseOrder());
            for (java.util.Map.Entry<String, Core.Count> m : found.summary.months.entrySet())
                years.computeIfAbsent(m.getKey().substring(0, 4), k -> new java.util.TreeMap<>(java.util.Collections.reverseOrder()))
                        .put(m.getKey(), m.getValue());
            // a ticked month with no file now must stay visible, or it could not be unticked
            for (String period : selection.toMap().getOrDefault(path, java.util.Collections.<String>emptyList())) {
                if (period.equals(Selection.ALL)) continue;
                java.util.TreeMap<String, Core.Count> y = years.computeIfAbsent(period.substring(0, 4),
                        k -> new java.util.TreeMap<>(java.util.Collections.reverseOrder()));
                if (period.length() > 4) y.putIfAbsent(period, new Core.Count());
            }
            for (java.util.Map.Entry<String, java.util.TreeMap<String, Core.Count>> y : years.entrySet()) {
                String year = y.getKey(), id = path + "/" + year;
                Selection.Plan sum = new Selection.Plan();
                for (Core.Count c : y.getValue().values()) sum.add(c);
                String text = (expanded.contains(id) ? "▾ " : "▸ ") + year + "   " + brief(sum.files, sum.verified, sum.toSend, sum.toSendBytes, sum.waiting)
                        + (selection.mark(path, year) == Selection.Mark.PARTIAL ? "\nsome months ticked" : "");
                if (Selection.validPeriod(year)) tick(selection, base, path, year, "All of " + year + ", including future months", 24);
                line(text, 24).setOnClickListener(v -> flip(id));
                if (!expanded.contains(id)) continue;
                for (java.util.Map.Entry<String, Core.Count> m : y.getValue().entrySet()) {
                    Core.Count c = m.getValue();
                    String month = m.getKey() + "   " + brief(c.files, c.verifiedFiles, c.missing, c.missingBytes, c.pending)
                            + (c.uncertainDates > 0 ? "\n" + c.uncertainDates + " with an uncertain date" : "");
                    if (Selection.validPeriod(m.getKey())) tick(selection, base, path, m.getKey(), month, 48);
                    else line(month + "\ndated before 2000: cannot be uploaded", 48);
                }
            }
        }
        if (folders.length() > 0) line("\nTap ▸ for years and months. Hold a folder to stop backing it up.", 0);
    }

    private String brief(int files, int verified, int missing, long missingBytes, int waiting) {
        if (files == 0) return "no files now";
        if (verified == files) return verified + "/" + files + " backed up";
        String s = verified + "/" + files + " backed up";
        if (missing > 0) s += " · " + missing + " to send, " + size(missingBytes);
        if (waiting > 0) s += " · " + waiting + " waiting for the gallery";
        return s;
    }

    private void flip(String id) {
        if (!expanded.remove(id)) expanded.add(id);
        render();
    }

    private TextView line(String text, int indent) {
        TextView v = new TextView(this);
        v.setText(text);
        v.setTextSize(15);
        v.setPadding(dp(indent), dp(4), 0, dp(4));
        folderList.addView(v);
        return v;
    }

    private void tick(Selection selection, int base, String path, String period, String text, int indent) {
        Selection.Mark mark = selection.mark(path, period);
        CheckBox box = new CheckBox(this);
        box.setText(text);
        box.setChecked(mark == Selection.Mark.ON || mark == Selection.Mark.COVERED);
        box.setEnabled(mark != Selection.Mark.COVERED); // untick the folder or year that covers it
        box.setOnClickListener(v -> choose(path, period, box.isChecked(), base));
        LinearLayout.LayoutParams at = new LinearLayout.LayoutParams(LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT);
        at.leftMargin = dp(indent);
        folderList.addView(box, at);
    }

    private int dp(int n) { return (int) (n * getResources().getDisplayMetrics().density); }

    private String describe(Core.Count n) {
        String s = n.verifiedFiles + "/" + n.files + " files backed up (" + n.percent() + "% by size), "
                + size(n.verifiedBytes) + " of " + size(n.bytes);
        for (java.util.Map.Entry<String, Core.Copy> c : n.copies.entrySet())
            s += "\n" + c.getValue().files + " of the backed up also on " + c.getKey();
        if (n.missing > 0) s += "\n" + n.missing + " not on the server";
        if (n.indexed > 0) s += "\n" + n.indexed + " waiting for the server to verify";
        if (n.pending > 0) s += "\n" + n.pending + " on the server, waiting to be imported (not backed up yet)";
        if (n.unchecked > 0) s += "\n" + n.unchecked + " not checked";
        if (n.uncertainDates > 0) s += "\n" + n.uncertainDates + " with an uncertain date";
        return s;
    }

    private String size(long bytes) { return android.text.format.Formatter.formatShortFileSize(this, bytes); }

    /** Walks shared storage one level at a time. */
    private void pick(String path) {
        if (!Config.canReadFiles(this)) { toast("Allow access to files first"); return; }
        if (Folders.prefix(this).isEmpty()) { toast("Connect to the hub once first"); return; }
        int base = Folders.revision(this);
        java.util.List<String> names = new java.util.ArrayList<>(), targets = new java.util.ArrayList<>();
        try {
            java.io.File dir = path.isEmpty() ? Config.storageRoot().getCanonicalFile() : Config.resolveFolder(path);
            if (!path.isEmpty()) {
                names.add("‹ Up");
                int slash = path.lastIndexOf('/');
                targets.add(slash < 0 ? "" : path.substring(0, slash));
            }
            for (java.io.File f : Folders.subfolders(dir)) {
                long[] n = Folders.count(f);
                names.add(f.getName() + (n[0] > 0 ? "  (" + n[0] + " media, " + size(n[1]) + ")" : ""));
                targets.add(Folders.relative(f));
            }
        } catch (IOException e) { toast(e.getMessage()); return; }
        AlertDialog.Builder d = new AlertDialog.Builder(this).setTitle(path.isEmpty() ? "Choose a folder" : path)
                .setItems(names.toArray(new String[0]), (x, which) -> pick(targets.get(which)))
                .setNegativeButton("Cancel", null);
        if (!path.isEmpty()) d.setPositiveButton("Select this folder", (x, w) -> askLabel(path, base));
        d.show();
    }

    private void askLabel(String path, int base) {
        EditText label = new EditText(this);
        label.setText(Core.suggestLabel(path, Folders.prefix(this)));
        label.setInputType(InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_FLAG_NO_SUGGESTIONS);
        new AlertDialog.Builder(this).setTitle("Label for " + path)
                .setMessage("Includes sub-folders. The gallery will show it under this name.").setView(label)
                .setPositiveButton("Add", (x, w) -> {
                    try {
                        org.json.JSONArray list = Folders.list(this);
                        list.put(new org.json.JSONObject().put("path", path).put("namespace", label.getText().toString().trim()));
                        save(list, base);
                    } catch (org.json.JSONException e) { toast(e.getMessage()); }
                }).setNegativeButton("Cancel", null).show();
    }

    private void confirmRemove(String path) {
        int base = Folders.revision(this);
        new AlertDialog.Builder(this).setTitle("Stop backing up " + path + "?")
                .setMessage("No files are deleted.")
                .setPositiveButton("Stop", (x, w) -> {
                    org.json.JSONArray list = Folders.list(this), keep = new org.json.JSONArray();
                    for (int i = 0; i < list.length(); i++)
                        if (!list.optJSONObject(i).optString("path").equals(path)) keep.put(list.optJSONObject(i));
                    save(keep, base);
                }).setNegativeButton("Cancel", null).show();
    }

    private void save(org.json.JSONArray list, int base) {
        try { Folders.set(this, list, base); }
        catch (IOException | org.json.JSONException e) { toast(e.getMessage()); return; }
        if (Config.enabled(this)) BackupService.start(this, BackupService.SCAN);
        render();
    }

    private void toast(String s) { Toast.makeText(this, s, Toast.LENGTH_LONG).show(); }

    private TextView text(String s, int sp) {
        TextView t = new TextView(this);
        t.setText(s);
        t.setTextSize(sp);
        root.addView(t);
        return t;
    }

    private EditText field(String hint, String value, int type) {
        EditText e = new EditText(this);
        e.setHint(hint);
        e.setInputType(type);
        e.setText(value);
        root.addView(e);
        return e;
    }

    private void check(String label, String key, boolean value) {
        CheckBox c = new CheckBox(this);
        c.setText(label);
        c.setChecked(value);
        c.setOnCheckedChangeListener((v, on) -> {
            Config.prefs(this).edit().putBoolean(key, on).apply();
            if (Config.enabled(this)) BackupService.start(this, BackupService.START);
        });
        root.addView(c);
    }

    private Button button(String label, View.OnClickListener l) {
        Button b = new Button(this);
        b.setText(label);
        b.setOnClickListener(l);
        root.addView(b);
        return b;
    }
}
