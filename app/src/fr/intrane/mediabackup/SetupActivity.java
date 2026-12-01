package fr.intrane.mediabackup;

import android.Manifest;
import android.app.Activity;
import android.content.Intent;
import android.content.SharedPreferences;
import android.net.Uri;
import android.os.*;
import android.provider.Settings;
import android.view.View;
import android.widget.*;
import org.json.JSONArray;
import org.json.JSONException;
import org.json.JSONObject;
import java.io.*;
import java.net.URL;
import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;
import java.security.NoSuchAlgorithmException;
import java.security.SecureRandom;
import javax.net.ssl.HttpsURLConnection;

/**
 * Opened by the setup code of the gallery page: confirm, connect, then the phone
 * settings backups need. It never replaces an existing connection, and connecting
 * uploads nothing.
 */
public class SetupActivity extends Activity {
    private static final int BG = 0xff101512, INK = 0xffe8eee9, DIM = 0xff9aa8a0, ACCENT = 0xff5cc69a, WARN = 0xfff0c267;
    private LinearLayout root;
    private SetupLink link;
    private String problem = "";
    private boolean connecting;

    @Override protected void onCreate(Bundle saved) {
        super.onCreate(saved);
        ScrollView scroll = new ScrollView(this);
        scroll.setBackgroundColor(BG);
        scroll.setFitsSystemWindows(true);
        if (Build.VERSION.SDK_INT >= 29) getWindow().getDecorView().setForceDarkAllowed(false);
        root = new LinearLayout(this);
        root.setOrientation(LinearLayout.VERTICAL);
        int pad = (int) (18 * getResources().getDisplayMetrics().density);
        root.setPadding(pad, pad, pad, pad);
        scroll.addView(root);
        setContentView(scroll);
        read(getIntent());
    }

    @Override protected void onNewIntent(Intent intent) {
        super.onNewIntent(intent);
        setIntent(intent);
        if (!connecting) { read(intent); render(); }
    }

    @Override protected void onResume() { super.onResume(); render(); }

    private void read(Intent intent) {
        link = null;
        problem = "";
        try { link = SetupLink.parse(intent.getDataString()); }
        catch (IllegalArgumentException e) { problem = e.getMessage(); }
    }

    private boolean connected() { return !Config.token(this).isEmpty(); }

    /** True when the link on screen is the very one that connected this phone. */
    private boolean connectedByThisLink() {
        return link != null && connected() && Config.prefs(this).getString("setupCode", "").equals(hash(link.code));
    }

    private void render() {
        root.removeAllViews();
        if (link == null) {
            say("Setup link not accepted", 21, INK);
            say(problem + ". Nothing was changed.", 15, WARN);
            button("Close", v -> finish());
        } else if (connectedByThisLink()) checklist();
        else if (connected()) {
            say("Already connected", 21, INK);
            say("Something asked to connect this app to " + link.host + ". This phone is already set up, so nothing was changed.", 15, WARN);
            say("A link or code never replaces a connection. To change servers on purpose, edit it by hand in the technical view, with backup off.", 14, DIM);
            button("Keep my setup", v -> finish());
        } else {
            say("Connect this phone?", 21, INK);
            say("\nGallery server\n" + link.host + "\n\nCertificate ends in\n" + link.pinEnd(), 16, INK);
            say("\nConnect only if you made this code on your own gallery page just now, and the certificate ending matches the page.", 14, DIM);
            say("Connecting uploads nothing. You choose what to back up afterwards.", 14, DIM);
            if (!problem.isEmpty()) say(problem, 15, WARN);
            if (connecting) say("Connecting…", 15, ACCENT);
            else {
                button(problem.isEmpty() ? "Connect" : "Try again", v -> connect());
                button("Cancel", v -> finish());
            }
        }
    }

    private void checklist() {
        say("Finish setting up", 21, INK);
        say("✓ Connected as " + Config.prefs(this).getString("device", ""), 16, ACCENT);
        boolean files = Config.canReadFiles(this);
        boolean battery = getSystemService(PowerManager.class).isIgnoringBatteryOptimizations(getPackageName());
        boolean autostart = Config.prefs(this).getBoolean("autostartConfirmed", false);
        boolean allFiles = Core.allFilesAccess(Build.VERSION.SDK_INT);
        step(files, "Let the app read your photos", allFiles
                ? "On the page that opens, switch on access to all files for Jana Backups. The app only reads; this version deletes nothing."
                : "Allow access to photos, media and files when asked.", allFiles ? "Open settings" : "Allow",
                v -> askStorage());
        step(battery, "Let it work in the background", "So backups continue with the screen off.", "Allow",
                v -> startActivity(new Intent(Settings.ACTION_REQUEST_IGNORE_BATTERY_OPTIMIZATIONS, Uri.parse("package:" + getPackageName()))));
        if ("xiaomi".equalsIgnoreCase(Build.MANUFACTURER))
            step(autostart, "Xiaomi: turn on Autostart", "Also set battery saver for this app to “No restrictions”. The app cannot check "
                    + "Autostart, so confirm it yourself. Without it, backups may stop after a restart or an update.", "I turned it on", v -> {
                Config.prefs(this).edit().putBoolean("autostartConfirmed", true).apply();
                render();
            });
        Button next = button("Next: choose photos", v -> {
            startActivity(new Intent(this, HomeActivity.class).putExtra("tab", "backup")
                    .addFlags(Intent.FLAG_ACTIVITY_CLEAR_TOP | Intent.FLAG_ACTIVITY_NEW_TASK));
            finish();
        });
        next.setEnabled(files && battery);
    }

    private void step(boolean done, String title, String text, String action, View.OnClickListener tap) {
        say("\n" + (done ? "✓ " : "○ ") + title, 17, done ? ACCENT : INK);
        if (done) return;
        say(text, 14, DIM);
        button(action, tap);
    }

    private void askStorage() {
        if (Core.allFilesAccess(Build.VERSION.SDK_INT))
            startActivity(new Intent(Settings.ACTION_MANAGE_APP_ALL_FILES_ACCESS_PERMISSION, Uri.parse("package:" + getPackageName())));
        else requestPermissions(new String[]{Manifest.permission.READ_EXTERNAL_STORAGE}, 1);
    }

    @Override public void onRequestPermissionsResult(int code, String[] permissions, int[] results) { render(); }

    /**
     * The phone makes its own token and sends only its hash with the one-time code. It
     * is stored first: if the answer is lost, trying again asks about the same token.
     */
    private void connect() {
        if (connected()) { render(); return; }
        connecting = true;
        problem = "";
        render();
        SetupLink asked = link;
        SharedPreferences prefs = Config.prefs(this);
        String codeHash = hash(asked.code);
        String[] pending = prefs.getString("enrolPending", "").split(":");
        final String token;
        if (pending.length == 2 && pending[0].equals(codeHash)) token = pending[1];
        else {
            byte[] random = new byte[32];
            new SecureRandom().nextBytes(random);
            token = hex(random);
            prefs.edit().putString("enrolPending", codeHash + ":" + token).commit();
        }
        new Thread(() -> {
            String failure = "", device = "";
            try { device = enrol(asked, token); }
            catch (Refused e) { failure = e.getMessage(); }
            catch (IOException | JSONException | RuntimeException e) {
                failure = "The gallery server did not answer, or its certificate did not match the code. Nothing was connected. "
                        + "Check the internet connection; if it keeps happening, do not continue.";
            }
            String why = failure, name = device;
            runOnUiThread(() -> {
                connecting = false;
                if (why.isEmpty()) save(asked, token, name);
                else problem = why;
                render();
            });
        }, "enrol").start();
    }

    private static final class Refused extends Exception { Refused(String m) { super(m); } }

    private static String enrol(SetupLink to, String token) throws IOException, JSONException, Refused {
        HttpsURLConnection c = (HttpsURLConnection) new URL(Config.checkedServer(to.server) + "/v1/enrol").openConnection();
        c.setSSLSocketFactory(Tls.pinned(to.pin));
        c.setHostnameVerifier((host, session) -> true); // the exact certificate is the identity
        c.setInstanceFollowRedirects(false);
        c.setConnectTimeout(15000);
        c.setReadTimeout(30000);
        c.setRequestMethod("POST");
        byte[] body = new JSONObject().put("code", to.code).put("tokenHash", hash(token)).toString().getBytes(StandardCharsets.UTF_8);
        try {
            c.setDoOutput(true);
            c.setFixedLengthStreamingMode(body.length);
            try (OutputStream o = c.getOutputStream()) { o.write(body); }
            int status = c.getResponseCode();
            if (status == 403) throw new Refused("This setup code has expired or was already used. On the gallery page choose “New code” and scan it.");
            if (status == 409) throw new Refused("This account already has the most phones allowed.");
            if (status == 429) throw new Refused("The server is busy. Wait a moment and try again.");
            if (status != 200) throw new IOException("hub answered " + status);
            try (InputStream in = c.getInputStream()) {
                byte[] b = new byte[512];
                int n = 0, got;
                while (n < b.length && (got = in.read(b, n, b.length - n)) > 0) n += got;
                String device = new JSONObject(new String(b, 0, n, StandardCharsets.UTF_8)).getString("device");
                if (!device.matches("[a-z][a-z0-9]{0,15}-[a-z0-9-]{1,24}")) throw new IOException("bad device name");
                return device;
            }
        } finally {
            c.disconnect();
        }
    }

    /** A new setup starts careful: uploads and mobile data off, nothing ticked, the camera folder listed. */
    private void save(SetupLink from, String token, String device) {
        if (connected()) return;
        Config.prefs(this).edit().putString("server", from.server).putString("token", token).putString("pin", from.pin)
                .putString("device", device).putString("setupCode", hash(from.code)).remove("enrolPending")
                .putBoolean("enabled", true).putBoolean("paused", false).putBoolean("uploads", false)
                .putBoolean("mobile", false).putBoolean("wifi", true).remove("selection").commit();
        if (Folders.list(this).length() == 0 && new File(Config.storageRoot(), "DCIM/Camera").isDirectory()) {
            try {
                Folders.set(this, new JSONArray().put(new JSONObject().put("path", "DCIM/Camera")
                        .put("namespace", Core.prefix(device) + "camera")), Folders.revision(this));
            } catch (IOException | JSONException e) { problem = "Add your camera folder in the technical view: " + e.getMessage(); }
        }
        BackupService.scheduleWatchdog(this);
        BackupService.start(this, BackupService.RECONNECT);
    }

    private static String hash(String s) {
        try { return hex(MessageDigest.getInstance("SHA-256").digest(s.getBytes(StandardCharsets.UTF_8))); }
        catch (NoSuchAlgorithmException e) { throw new IllegalStateException(e); }
    }

    private static String hex(byte[] bytes) {
        StringBuilder s = new StringBuilder();
        for (byte b : bytes) s.append(String.format("%02x", b & 0xff));
        return s.toString();
    }

    private void say(String text, int sp, int color) {
        TextView t = new TextView(this);
        t.setText(text);
        t.setTextSize(sp);
        t.setTextColor(color);
        t.setPadding(0, 6, 0, 6);
        root.addView(t);
    }

    private Button button(String label, View.OnClickListener tap) {
        Button b = new Button(this);
        b.setText(label);
        b.setAllCaps(false);
        b.setOnClickListener(tap);
        root.addView(b);
        return b;
    }
}
