package fr.intrane.mediabackup;

import android.app.Activity;
import android.app.AlertDialog;
import android.content.Intent;
import android.graphics.Bitmap;
import android.graphics.Color;
import android.net.Uri;
import android.util.Size;
import android.view.Gravity;
import android.view.View;
import android.widget.*;
import java.util.*;

/**
 * The phone's Trash: what Android moved there (by Cleanup, or by other apps), with restore
 * and delete for good, for one, several or all. Phone copies only: nothing here talks to a
 * server or touches a backup. Deleting for good is asked twice: here, then by Android.
 */
public final class PhoneTrashActivity extends Activity {
    private LinearLayout list;
    private TextView summary;
    private Button restore, delete;
    private List<PhoneTrash.Item> items = new ArrayList<>();
    private final Set<Uri> picked = new LinkedHashSet<>();
    private final android.os.Handler ui = new android.os.Handler(android.os.Looper.getMainLooper());

    @Override protected void onCreate(android.os.Bundle b) {
        super.onCreate(b);
        LinearLayout root = new LinearLayout(this);
        root.setOrientation(LinearLayout.VERTICAL);
        root.setBackgroundColor(HomeActivity.BG);
        root.setPadding(dp(14), dp(30), dp(14), dp(8));
        root.addView(text("Phone Trash", 22, HomeActivity.INK));
        root.addView(text("Photos and videos Android has put in its Trash, by Cleanup or by other apps. Restore brings them back. "
                + "Delete removes them from this phone for good and frees the space. Backups on the server are never touched. "
                + "Items marked ✓ were moved here by this app after their backups were checked.", 13, HomeActivity.DIM));
        summary = text("", 14, HomeActivity.INK);
        root.addView(summary);
        LinearLayout pick = new LinearLayout(this);
        pick.addView(button("Select all", v -> { for (PhoneTrash.Item i : items) picked.add(i.uri); draw(); }));
        pick.addView(button("Select ✓ only", v -> { picked.clear(); for (PhoneTrash.Item i : items) if (i.mine) picked.add(i.uri); draw(); }));
        pick.addView(button("None", v -> { picked.clear(); draw(); }));
        root.addView(pick);
        ScrollView sv = new ScrollView(this);
        list = new LinearLayout(this);
        list.setOrientation(LinearLayout.VERTICAL);
        sv.addView(list);
        root.addView(sv, new LinearLayout.LayoutParams(-1, 0, 1));
        LinearLayout act = new LinearLayout(this);
        restore = button("Restore", v -> ask(false));
        delete = button("Delete for good", v -> ask(true));
        act.addView(restore);
        act.addView(delete);
        root.addView(act);
        setContentView(root);
        if (!PhoneTrash.supported()) summary.setText("The phone's Trash needs Android 11 or later.");
    }

    @Override protected void onResume() { super.onResume(); load(); }

    private void load() {
        if (!PhoneTrash.supported()) return;
        new Thread(() -> {
            List<PhoneTrash.Item> got;
            try { got = PhoneTrash.list(this); } catch (RuntimeException e) { got = new ArrayList<>(); }
            final List<PhoneTrash.Item> now = got;
            PhoneTrash.forget(this, now);
            ui.post(() -> {
                items = now;
                Set<Uri> here = new HashSet<>();
                for (PhoneTrash.Item i : now) here.add(i.uri);
                picked.retainAll(here);
                draw();
            });
        }, "phone-trash-list").start();
    }

    private void draw() {
        long bytes = 0, chosen = 0;
        for (PhoneTrash.Item i : items) { bytes += i.size; if (picked.contains(i.uri)) chosen += i.size; }
        summary.setText(items.isEmpty() ? "The Trash is empty." : items.size() + " in the Trash, " + Formatter(bytes)
                + (picked.isEmpty() ? "" : "\nSelected: " + picked.size() + ", " + Formatter(chosen)));
        restore.setEnabled(!picked.isEmpty());
        delete.setEnabled(!picked.isEmpty());
        list.removeAllViews();
        for (PhoneTrash.Item i : items) list.addView(row(i));
    }

    private View row(PhoneTrash.Item i) {
        LinearLayout r = new LinearLayout(this);
        r.setGravity(Gravity.CENTER_VERTICAL);
        r.setPadding(0, dp(4), 0, dp(4));
        CheckBox box = new CheckBox(this);
        box.setChecked(picked.contains(i.uri));
        box.setOnCheckedChangeListener((x, on) -> { if (on) picked.add(i.uri); else picked.remove(i.uri); refreshButtons(); });
        r.addView(box);
        ImageView pic = new ImageView(this);
        pic.setScaleType(ImageView.ScaleType.CENTER_CROP);
        pic.setBackgroundColor(HomeActivity.CARD);
        pic.setContentDescription("Preview " + i.name);
        pic.setOnClickListener(v -> preview(i));
        r.addView(pic, new LinearLayout.LayoutParams(dp(56), dp(56)));
        new Thread(() -> {
            try {
                Bitmap bm = getContentResolver().loadThumbnail(i.uri, new Size(160, 160), null);
                ui.post(() -> pic.setImageBitmap(bm));
            } catch (Exception | Error e) { /* no preview: the grey square stays */ }
        }, "phone-trash-thumb").start();
        LinearLayout words = new LinearLayout(this);
        words.setOrientation(LinearLayout.VERTICAL);
        words.setPadding(dp(10), 0, 0, 0);
        words.addView(text((i.mine ? "✓ " : "") + i.name, 14, HomeActivity.INK));
        long days = i.expires <= 0 ? -1 : Math.max(0, (i.expires - System.currentTimeMillis() / 1000 + 86399) / 86400);
        words.addView(text(Formatter(i.size) + (days < 0 ? "" : "  ·  gone for good in " + days + " days")
                + (i.mine ? "" : "  ·  not moved by this app"), 12, HomeActivity.DIM));
        r.addView(words, new LinearLayout.LayoutParams(0, -2, 1));
        return r;
    }

    /** Full screen look at one trashed photo (a video plays if Android lets us, else shows a frame), with restore and delete. */
    private void preview(PhoneTrash.Item i) {
        android.app.Dialog d = new android.app.Dialog(this, android.R.style.Theme_DeviceDefault_NoActionBar);
        LinearLayout c = new LinearLayout(this);
        c.setOrientation(LinearLayout.VERTICAL);
        c.setBackgroundColor(HomeActivity.BG);
        c.setFitsSystemWindows(true);
        c.setPadding(dp(12), dp(12), dp(12), dp(12));
        c.addView(text(i.name + "  ·  " + Formatter(i.size), 14, HomeActivity.INK));
        FrameLayout frame = new FrameLayout(this);
        ImageView image = new ImageView(this);
        image.setScaleType(ImageView.ScaleType.FIT_CENTER);
        frame.addView(image, new FrameLayout.LayoutParams(-1, -1));
        c.addView(frame, new LinearLayout.LayoutParams(-1, 0, 1));
        new Thread(() -> {
            try {
                Bitmap bm = getContentResolver().loadThumbnail(i.uri, new Size(1600, 1600), null);
                ui.post(() -> image.setImageBitmap(bm));
            } catch (Exception | Error e) { ui.post(() -> Toast.makeText(this, "No preview for this file.", Toast.LENGTH_SHORT).show()); }
        }, "phone-trash-preview").start();
        if (i.video) {
            VideoView video = new VideoView(this);
            video.setVideoURI(i.uri);
            video.setOnPreparedListener(x -> { frame.removeView(image); video.start(); });
            video.setOnErrorListener((x, a, b) -> { frame.removeView(video); return true; });
            frame.addView(video, 0, new FrameLayout.LayoutParams(-1, -1, Gravity.CENTER));
            video.setOnClickListener(v -> { if (video.isPlaying()) video.pause(); else video.start(); });
        }
        LinearLayout act = new LinearLayout(this);
        act.addView(button("Close", v -> d.dismiss()));
        act.addView(button("Restore", v -> { d.dismiss(); picked.clear(); picked.add(i.uri); ask(false); }));
        act.addView(button("Delete", v -> { d.dismiss(); picked.clear(); picked.add(i.uri); ask(true); }));
        c.addView(act);
        d.setContentView(c);
        d.show();
    }

    private void refreshButtons() {
        restore.setEnabled(!picked.isEmpty());
        delete.setEnabled(!picked.isEmpty());
    }

    private void ask(boolean forever) {
        final List<Uri> uris = new ArrayList<>(picked);
        if (uris.isEmpty()) return;
        int others = 0;
        for (PhoneTrash.Item i : items) if (picked.contains(i.uri) && !i.mine) others++;
        long bytes = 0;
        for (PhoneTrash.Item i : items) if (picked.contains(i.uri)) bytes += i.size;
        String what = uris.size() + (uris.size() == 1 ? " file" : " files") + ", " + Formatter(bytes);
        if (!forever) {
            run(false, uris);
            return;
        }
        String msg = what + " will be deleted from this phone for good. This cannot be undone here."
                + "\nBackups on the server are not touched."
                + (others > 0 ? "\n\n⚠ " + others + " of them were not moved here by this app, so this app cannot tell whether they are backed up."
                        + " Restore them if unsure." : "")
                + "\n\nAndroid will ask once more.";
        new AlertDialog.Builder(this).setTitle("Delete for good?").setMessage(msg)
                .setPositiveButton("Delete", (x, w) -> run(true, uris)).setNegativeButton("Cancel", null).show();
    }

    private void run(boolean forever, List<Uri> uris) {
        try {
            if (forever) PhoneTrash.deleteForGood(this, uris); else PhoneTrash.restore(this, uris);
        } catch (Exception e) { Toast.makeText(this, "Android refused: " + e.getMessage(), Toast.LENGTH_LONG).show(); }
    }

    @Override protected void onActivityResult(int request, int result, Intent data) {
        super.onActivityResult(request, result, data);
        if (request != PhoneTrash.REQUEST) return;
        Toast.makeText(this, result == RESULT_OK ? "Done." : "Nothing was changed.", Toast.LENGTH_SHORT).show();
        if (result == RESULT_OK) picked.clear();
        load();
        if (result == RESULT_OK && Config.enabled(this)) BackupService.start(this, BackupService.SCAN);
    }

    private String Formatter(long n) { return android.text.format.Formatter.formatShortFileSize(this, n); }
    private int dp(int n) { return (int) (n * getResources().getDisplayMetrics().density); }

    private TextView text(String s, int sp, int color) {
        TextView t = new TextView(this);
        t.setText(s);
        t.setTextSize(sp);
        t.setTextColor(color);
        t.setPadding(0, dp(3), 0, dp(3));
        return t;
    }

    private Button button(String s, View.OnClickListener tap) {
        Button b = new Button(this);
        b.setText(s);
        b.setAllCaps(false);
        b.setOnClickListener(tap);
        return b;
    }
}
