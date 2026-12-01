package fr.intrane.mediabackup;

import android.app.Activity;
import android.app.Dialog;
import android.content.res.ColorStateList;
import android.graphics.Color;
import android.graphics.Typeface;
import android.graphics.drawable.ColorDrawable;
import android.graphics.drawable.GradientDrawable;
import android.view.Gravity;
import android.view.View;
import android.widget.*;
import org.json.JSONException;
import org.json.JSONObject;
import java.io.*;
import java.net.URL;
import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;
import java.security.NoSuchAlgorithmException;
import java.util.*;
import javax.net.ssl.HttpsURLConnection;

/**
 * "Check backup health": rereads the phone file, then asks the hub about one disk at
 * a time and shows each answer as it arrives. Reads only, everywhere.
 */
final class CheckDialog {
    private static final int FULL_TIMEOUT = 16 * 60 * 1000, QUICK_TIMEOUT = 90 * 1000;
    private final Activity activity;
    private final Cleanup.Photo photo;
    private final List<String> disks;
    private final Map<String, LiveCheck.Answer> answers = new LinkedHashMap<>(); // main thread only
    private LiveCheck.Phone phone = LiveCheck.Phone.CHECKING;
    private Dialog dialog;
    private LinearLayout places;
    private TextView mark, title, body, stamp, more, technical;
    private ProgressBar spinner;
    private Button thorough;
    private boolean full, running, open;
    private volatile int run; // answers of an abandoned run are ignored, and it stops asking

    private final Set<String> noVideos;

    CheckDialog(Activity activity, Cleanup.Photo photo, Collection<String> reported, Set<String> noVideos) {
        this.noVideos = noVideos;
        this.activity = activity;
        this.photo = photo;
        disks = LiveCheck.disks(reported);
    }

    void show() {
        LinearLayout sheet = column();
        sheet.setPadding(dp(20), dp(22), dp(20), dp(16));
        sheet.setBackground(rounded(HomeActivity.CARD, 24));

        FrameLayout badge = new FrameLayout(activity);
        mark = text("", 30, Color.WHITE);
        mark.setGravity(Gravity.CENTER);
        badge.addView(mark, new FrameLayout.LayoutParams(-1, -1));
        spinner = new ProgressBar(activity);
        spinner.setIndeterminateTintList(ColorStateList.valueOf(HomeActivity.ACCENT));
        badge.addView(spinner, new FrameLayout.LayoutParams(-1, -1));
        LinearLayout.LayoutParams round = new LinearLayout.LayoutParams(dp(60), dp(60));
        round.gravity = Gravity.CENTER_HORIZONTAL;
        sheet.addView(badge, round);

        title = centered(sheet, 20, HomeActivity.INK, 14);
        title.setTypeface(Typeface.DEFAULT_BOLD);
        body = centered(sheet, 15, HomeActivity.DIM, 6);
        places = column();
        places.setPadding(0, dp(10), 0, 0);
        sheet.addView(places);
        stamp = centered(sheet, 12, HomeActivity.DIM, 10);

        more = centered(sheet, 13, HomeActivity.DIM, 8);
        more.setPadding(0, dp(6), 0, dp(6));
        more.setOnClickListener(v -> { open = !open; render(); });
        technical = text("", 12, HomeActivity.DIM);
        sheet.addView(technical);

        thorough = button("Check thoroughly", true);
        thorough.setOnClickListener(v -> start(true));
        sheet.addView(thorough, buttonSpace(14));
        Button done = button("Done", false);
        done.setOnClickListener(v -> dialog.dismiss());
        sheet.addView(done, buttonSpace(8));

        ScrollView scroll = new ScrollView(activity);
        scroll.addView(sheet);
        dialog = new Dialog(activity, android.R.style.Theme_DeviceDefault_Dialog_NoActionBar);
        dialog.setContentView(scroll);
        dialog.getWindow().setBackgroundDrawable(new ColorDrawable(Color.TRANSPARENT));
        dialog.setOnDismissListener(d -> run++);
        dialog.show();
        dialog.getWindow().setLayout((int) (activity.getResources().getDisplayMetrics().widthPixels * 0.92f), -2);
        start(false);
    }

    private void start(boolean wanted) {
        if (running) return;
        full = wanted;
        running = true;
        phone = LiveCheck.Phone.CHECKING;
        answers.clear();
        render();
        int mine = ++run;
        new Thread(() -> {
            LiveCheck.Phone local = readPhone(mine);
            post(mine, () -> phone = local);
            for (String disk : disks) {
                if (run != mine) return;
                LiveCheck.Answer a = ask(disk, wanted);
                post(mine, () -> answers.put(disk, a));
            }
            post(mine, () -> running = false);
        }, "check-one").start();
    }

    private void post(int mine, Runnable change) {
        activity.runOnUiThread(() -> {
            if (run != mine) return;
            change.run();
            render();
        });
    }

    private void render() {
        LiveCheck.Summary sum = LiveCheck.summary(phone, answers, full, running,
                LiveCheck.oneDiskOnly(photo.why, disks));
        boolean pending = sum.tone == LiveCheck.Tone.PENDING;
        spinner.setVisibility(pending ? View.VISIBLE : View.GONE);
        mark.setVisibility(pending ? View.GONE : View.VISIBLE);
        mark.setText(symbol(sum.tone));
        GradientDrawable circle = rounded(fill(sum.tone), 30);
        mark.setBackground(circle);
        title.setText(sum.title);
        body.setText(sum.body);

        places.removeAllViews();
        for (LiveCheck.Row r : LiveCheck.rows(phone, disks, answers, full, running,
                photo.video() ? noVideos : Collections.emptySet())) {
            LinearLayout line = new LinearLayout(activity);
            line.setGravity(Gravity.CENTER_VERTICAL);
            line.setPadding(dp(14), dp(11), dp(14), dp(11));
            line.setBackground(rounded(HomeActivity.BG, 14));
            TextView dot = text(symbol(r.tone), 13, Color.WHITE);
            dot.setGravity(Gravity.CENTER);
            dot.setBackground(rounded(fill(r.tone), 12));
            line.addView(dot, new LinearLayout.LayoutParams(dp(24), dp(24)));
            TextView name = text(r.name, 15, HomeActivity.INK);
            name.setPadding(dp(12), 0, dp(8), 0);
            line.addView(name, new LinearLayout.LayoutParams(0, -2, 1));
            line.addView(text(r.state, 13, r.tone == LiveCheck.Tone.WARN || r.tone == LiveCheck.Tone.BAD
                    ? HomeActivity.WARN : HomeActivity.DIM));
            line.setContentDescription(r.name + ": " + r.state);
            LinearLayout.LayoutParams at = new LinearLayout.LayoutParams(-1, -2);
            at.topMargin = dp(8);
            places.addView(line, at);
        }

        stamp.setVisibility(running ? View.GONE : View.VISIBLE);
        if (!running) stamp.setText("Checked at " + android.text.format.DateFormat.getTimeFormat(activity).format(new Date())
                + ". This shows how things were just then.\nNothing was changed or deleted.");
        more.setText(open ? "Hide details" : "Show details");
        technical.setVisibility(open ? View.VISIBLE : View.GONE);
        technical.setText(photo.name() + "\n" + (full ? "thorough: contents reread\n" : "quick: listed, right size\n")
                + LiveCheck.details(disks, answers));
        thorough.setVisibility(full && !running ? View.GONE : View.VISIBLE);
        thorough.setEnabled(!running);
        thorough.setAlpha(running ? 0.4f : 1);
    }

    // ---- looks

    private static String symbol(LiveCheck.Tone t) {
        return t == LiveCheck.Tone.GOOD ? "✓" : t == LiveCheck.Tone.ONE ? "1" : t == LiveCheck.Tone.BAD ? "✕" : t == LiveCheck.Tone.WARN ? "!" : "…";
    }

    private static int fill(LiveCheck.Tone t) {
        return t == LiveCheck.Tone.GOOD ? HomeActivity.YES : t == LiveCheck.Tone.ONE ? HomeActivity.ONE : t == LiveCheck.Tone.BAD ? HomeActivity.HEART
                : t == LiveCheck.Tone.WARN ? 0xff9a6b12 : HomeActivity.NO;
    }

    private int dp(int n) { return (int) (n * activity.getResources().getDisplayMetrics().density); }

    private LinearLayout column() {
        LinearLayout l = new LinearLayout(activity);
        l.setOrientation(LinearLayout.VERTICAL);
        return l;
    }

    private GradientDrawable rounded(int color, int radius) {
        GradientDrawable d = new GradientDrawable();
        d.setColor(color);
        d.setCornerRadius(dp(radius));
        return d;
    }

    private TextView text(String s, int sp, int color) {
        TextView t = new TextView(activity);
        t.setText(s);
        t.setTextSize(sp);
        t.setTextColor(color);
        return t;
    }

    private TextView centered(LinearLayout into, int sp, int color, int above) {
        TextView t = text("", sp, color);
        t.setGravity(Gravity.CENTER_HORIZONTAL);
        LinearLayout.LayoutParams at = new LinearLayout.LayoutParams(-1, -2);
        at.topMargin = dp(above);
        into.addView(t, at);
        return t;
    }

    private Button button(String label, boolean primary) {
        Button b = new Button(activity);
        b.setText(label);
        b.setAllCaps(false);
        b.setTextSize(15);
        b.setStateListAnimator(null);
        GradientDrawable shape = rounded(primary ? HomeActivity.ACCENT : Color.TRANSPARENT, 22);
        if (!primary) shape.setStroke(dp(1), HomeActivity.LINE);
        b.setBackground(shape);
        b.setTextColor(primary ? HomeActivity.ON_ACCENT : HomeActivity.INK);
        return b;
    }

    private LinearLayout.LayoutParams buttonSpace(int above) {
        LinearLayout.LayoutParams at = new LinearLayout.LayoutParams(-1, dp(46));
        at.topMargin = dp(above);
        return at;
    }

    /** The phone's file is reread: the cached hash would only repeat what was true before. */
    private LiveCheck.Phone readPhone(int mine) {
        File file = new File(photo.path);
        try (InputStream in = new FileInputStream(file)) {
            MessageDigest d = MessageDigest.getInstance("SHA-256");
            byte[] b = new byte[256 * 1024];
            long total = 0;
            for (int n = in.read(b); n > 0; n = in.read(b)) {
                d.update(b, 0, n);
                total += n;
                if (run != mine) return LiveCheck.Phone.UNREADABLE;
            }
            StringBuilder hex = new StringBuilder();
            for (byte x : d.digest()) hex.append(String.format("%02x", x & 0xff));
            return total == photo.size && hex.toString().equals(photo.sha) ? LiveCheck.Phone.SAME : LiveCheck.Phone.CHANGED;
        } catch (IOException | NoSuchAlgorithmException e) {
            return LiveCheck.Phone.UNREADABLE;
        }
    }

    private LiveCheck.Answer ask(String disk, boolean wanted) {
        String blocked = !Config.enabled(activity) ? LiveCheck.OFF : Config.networkBlock(activity);
        if (blocked != null) return new LiveCheck.Answer(LiveCheck.UNKNOWN, blocked, 0);
        HttpsURLConnection c = null;
        try {
            c = (HttpsURLConnection) new URL(Config.checkedServer(Config.server(activity)) + "/v1/item-check").openConnection();
            String pin = Config.pin(activity);
            if (!pin.isEmpty()) {
                c.setSSLSocketFactory(Tls.pinned(pin));
                c.setHostnameVerifier((host, session) -> true); // the exact certificate is the identity
            }
            c.setInstanceFollowRedirects(false);
            c.setConnectTimeout(15000);
            c.setReadTimeout(wanted ? FULL_TIMEOUT : QUICK_TIMEOUT);
            c.setRequestMethod("POST");
            c.setRequestProperty("Authorization", "Bearer " + Config.token(activity));
            byte[] body = new JSONObject().put("sha256", photo.sha).put("size", photo.size).put("disk", disk).put("full", wanted)
                    .toString().getBytes(StandardCharsets.UTF_8);
            c.setDoOutput(true);
            c.setFixedLengthStreamingMode(body.length);
            try (OutputStream o = c.getOutputStream()) { o.write(body); }
            int status = c.getResponseCode();
            if (status == 404) return new LiveCheck.Answer(LiveCheck.UNKNOWN, "the server does not offer this check yet", 0);
            if (status == 429) return new LiveCheck.Answer(LiveCheck.UNKNOWN, "the server is busy with another check: try again later", 0);
            if (status != 200) return new LiveCheck.Answer(LiveCheck.UNKNOWN, "the server answered " + status, 0);
            try (InputStream in = c.getInputStream()) {
                byte[] b = new byte[2048];
                int n = 0, got;
                while (n < b.length && (got = in.read(b, n, b.length - n)) > 0) n += got;
                JSONObject a = new JSONObject(new String(b, 0, n, StandardCharsets.UTF_8));
                if (!disk.equals(a.getString("disk")) || a.getBoolean("full") != wanted) throw new JSONException("another question");
                return new LiveCheck.Answer(a.getString("status"), a.getString("detail"), a.getLong("at"));
            }
        } catch (IOException | JSONException | RuntimeException e) {
            return new LiveCheck.Answer(LiveCheck.UNKNOWN, "no answer from the server", 0);
        } finally {
            if (c != null) c.disconnect();
        }
    }
}
