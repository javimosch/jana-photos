package fr.intrane.mediabackup;

import android.provider.MediaStore;
import android.os.Looper;
import android.os.Handler;
import android.net.Uri;
import android.database.ContentObserver;
import android.app.*;
import android.app.job.JobInfo;
import android.app.job.JobScheduler;
import android.content.ComponentName;
import android.content.Context;
import android.content.Intent;
import android.net.ConnectivityManager;
import android.net.Network;
import android.os.Build;
import android.os.IBinder;
import android.util.Log;
import org.json.JSONException;
import org.json.JSONObject;
import java.io.IOException;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.ScheduledExecutorService;
import java.util.concurrent.ScheduledFuture;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicBoolean;
import java.util.ArrayList;
import java.util.List;
import java.util.Map;
import android.os.PowerManager;

/** Foreground service: keeps the connection to the hub open and runs scans. No media is uploaded yet. */
public class BackupService extends Service {
    static final String START = "fr.intrane.mediabackup.START", RECONNECT = "fr.intrane.mediabackup.RECONNECT";
    static final String OPENED = "fr.intrane.mediabackup.OPENED"; // someone is looking
    private static final String TAG = "MediaBackup", CHANNEL = "backup", FOLDER_CHANNEL = "folders";
    static final String SCAN = "fr.intrane.mediabackup.SCAN";
    private static final long STALE = 60 * 60 * 1000L, MAX_RETRY = 300;

    private final ExecutorService sender = Executors.newSingleThreadExecutor();
    private final ScheduledExecutorService scanner = Executors.newSingleThreadScheduledExecutor();
    private final AtomicBoolean scanQueued = new AtomicBoolean();
    private ScheduledFuture<?> again; // only touched on the scanner thread
    private HashCache cache;
    private int failures; // only touched on the scanner thread
    private final Core.FollowUp followUp = new Core.FollowUp(); // only touched on the scanner thread
    private volatile long dueAt; // elapsedRealtime of the next follow-up, 0 when none
    private final Core.NewMedia newMedia = new Core.NewMedia(); // only touched on the main thread
    private final Handler main = new Handler(Looper.getMainLooper());
    private PowerManager.WakeLock settling; // keeps the phone awake for the short wait after a change
    private final Runnable scanNewMedia = () -> {
        newMedia.scanning(android.os.SystemClock.elapsedRealtime());
        requestScan(); // takes its own wake lock
        if (settling.isHeld()) settling.release();
    };
    private final ContentObserver mediaObserver = new ContentObserver(main) {
        @Override public void onChange(boolean selfChange) {
            if (!running || !Config.enabled(BackupService.this)) return;
            long wait = newMedia.change(android.os.SystemClock.elapsedRealtime());
            main.removeCallbacks(scanNewMedia);
            settling.acquire(Core.NewMedia.LONGEST + 30 * 1000L);
            main.postDelayed(scanNewMedia, wait);
        }
    };
    private volatile WebSocket socket;
    private volatile boolean welcomed, running = true;
    private volatile Network network;
    private Thread link;

    private final ConnectivityManager.NetworkCallback networkCallback = new ConnectivityManager.NetworkCallback() {
        @Override public void onAvailable(Network n) {
            // a socket opened on the previous network is dead: do not wait for the timeout
            if (!n.equals(network)) { network = n; reconnect(); }
        }
        @Override public void onLost(Network n) {
            if (n.equals(network)) { network = null; reconnect(); }
        }
    };

    static void start(Context c, String action) {
        Intent i = new Intent(c, BackupService.class).setAction(action);
        if (Build.VERSION.SDK_INT >= 26) c.startForegroundService(i); else c.startService(i);
    }

    static void scheduleWatchdog(Context c) {
        c.getSystemService(JobScheduler.class).schedule(new JobInfo.Builder(1, new ComponentName(c, WatchdogJob.class))
                .setPeriodic(15 * 60 * 1000L).setRequiredNetworkType(JobInfo.NETWORK_TYPE_ANY).setPersisted(true).build());
    }

    static void cancelWatchdog(Context c) { c.getSystemService(JobScheduler.class).cancel(1); }

    @Override public void onCreate() {
        super.onCreate();
        Cleanup.useGalleryDisk(Config.prefs(this).getString("galleryDisk", ""));
        if (Build.VERSION.SDK_INT >= 26)
            getSystemService(NotificationManager.class)
                    .createNotificationChannel(new NotificationChannel(CHANNEL, "Backup", NotificationManager.IMPORTANCE_LOW));
        if (Build.VERSION.SDK_INT >= 26)
            getSystemService(NotificationManager.class).createNotificationChannel(
                    new NotificationChannel(FOLDER_CHANNEL, "Remote changes", NotificationManager.IMPORTANCE_DEFAULT));
        announcePending();
        cache = new HashCache(this);
        startForeground(1, notification());
        link = new Thread(this::connectLoop, "command-link");
        link.start();
        getSystemService(ConnectivityManager.class).registerDefaultNetworkCallback(networkCallback);
        settling = getSystemService(PowerManager.class).newWakeLock(PowerManager.PARTIAL_WAKE_LOCK, "mediabackup:new");
        settling.setReferenceCounted(false);
        // a hint only: the hourly check still finds what Android does not report
        for (Uri media : new Uri[]{MediaStore.Images.Media.EXTERNAL_CONTENT_URI, MediaStore.Video.Media.EXTERNAL_CONTENT_URI}) {
            try { getContentResolver().registerContentObserver(media, true, mediaObserver); }
            catch (RuntimeException e) { Log.w(TAG, "cannot watch for new media: " + e); }
        }
    }

    @Override public int onStartCommand(Intent intent, int flags, int startId) {
        if (!Config.enabled(this)) { stopSelf(); return START_NOT_STICKY; }
        if (intent != null && RECONNECT.equals(intent.getAction())) reconnect();
        else if (socket == null) link.interrupt(); // retry now instead of finishing the back-off
        else publish();
        String action = intent == null ? null : intent.getAction();
        // The timer below sleeps while the phone does. The watchdog (about every 15 min)
        // and opening the app run a follow-up that is overdue, or old when looked at.
        long due = dueAt, age = System.currentTimeMillis() - Inventory.report.at;
        boolean overdue = due > 0 && android.os.SystemClock.elapsedRealtime() >= due;
        boolean looking = OPENED.equals(action) && due > 0 && age > 60 * 1000L;
        if (SCAN.equals(action) || overdue || looking || age > STALE
                || Inventory.report.revision != Folders.revision(this)) requestScan();
        return START_STICKY;
    }

    /** One scan at a time; a request made during a scan runs after it. */
    private void requestScan() {
        if (!running || !scanQueued.compareAndSet(false, true)) return;
        scanner.execute(() -> {
            scanQueued.set(false);
            if (again != null) { again.cancel(false); again = null; }
            dueAt = 0;
            Inventory.nextCheckAt = 0;
            if (!running || Config.paused(this)) return;
            android.os.Process.setThreadPriority(android.os.Process.THREAD_PRIORITY_BACKGROUND);
            PowerManager.WakeLock lock = getSystemService(PowerManager.class)
                    .newWakeLock(PowerManager.PARTIAL_WAKE_LOCK, "mediabackup:scan");
            lock.acquire(60 * 60 * 1000L);
            try {
                Inventory.Next next = new Inventory(this, this::publish).run(cache);
                // after failures wait 30s, 60s, 120s ... at most 5 minutes
                failures = next == Inventory.Next.RETRY ? failures + 1 : 0;
                long wait = next == Inventory.Next.CONTINUE ? 1 : next == Inventory.Next.LATER ? MAX_RETRY
                        : next == Inventory.Next.RETRY ? Math.min(MAX_RETRY, 30L << Math.min(4, failures - 1)) : 0;
                long follow = followUpSeconds();
                if (follow > 0 && (wait == 0 || follow < wait)) wait = follow;
                if (wait > 0 && running) {
                    again = scanner.schedule(this::requestScan, wait, TimeUnit.SECONDS);
                    dueAt = android.os.SystemClock.elapsedRealtime() + wait * 1000;
                    Inventory.nextCheckAt = System.currentTimeMillis() + wait * 1000;
                    publish();
                }
            } finally { if (lock.isHeld()) lock.release(); }
        });
    }

    private void reconnect() {
        WebSocket s = socket;
        if (s != null) s.close();
        link.interrupt();
    }

    private void connectLoop() {
        long delay = 2000;
        while (running) {
            try (WebSocket s = new WebSocket(Config.checkedServer(Config.server(this)), "/ws", Config.token(this), Config.pin(this))) {
                socket = s;
                s.send(State.hello(this).toString());
                while (running) {
                    JSONObject m = new JSONObject(s.receive());
                    String type = m.getString("type");
                    if (type.equals("welcome") && m.getInt("v") == State.PROTOCOL) {
                        welcomed = true;
                        delay = 2000;
                        Config.prefs(this).edit().putString("device", m.getString("device")).commit();
                        State.connection = "connected as " + m.getString("device");
                        Log.i(TAG, State.connection);
                        publish();
                        // whatever the lost connection interrupted continues now
                        if (!Inventory.report.phase.equals("done") || Config.uploads(this)) requestScan();
                    } else if (type.equals("command") && welcomed) handle(s, m);
                    else if (type.equals("error")) throw new IOException("hub: " + m.optString("error"));
                    else throw new IOException("unexpected message: " + type);
                }
            } catch (IOException | JSONException | RuntimeException e) {
                State.connection = "not connected: " + e.getMessage();
                Log.w(TAG, State.connection);
            }
            welcomed = false;
            socket = null;
            if (!running) break;
            publish();
            try { Thread.sleep(delay); delay = Math.min(delay * 2, 60000); }
            catch (InterruptedException e) { delay = 2000; }
        }
    }

    /** Runs a command. Changes happen once; questions are simply answered again. */
    private void handle(WebSocket s, JSONObject m) throws JSONException, IOException {
        String id = m.getString("id"), cmd = m.getString("cmd");
        JSONObject ack = new JSONObject().put("type", "ack").put("v", State.PROTOCOL).put("id", id);
        if (cmd.equals("status") || cmd.equals("list_dirs")) {
            try {
                if (cmd.equals("list_dirs")) {
                    JSONObject args = m.optJSONObject("args");
                    ack.put("data", Folders.browse(args == null ? "" : args.optString("path"))
                            .put("revision", Folders.revision(this)));
                }
                ack.put("ok", true);
            } catch (JSONException | IOException e) {
                ack.put("ok", false).put("error", "command rejected: " + e.getMessage());
            }
        } else {
            Once.Ack done = Once.run(Config.store(this), id, changes -> change(cmd, m, changes));
            ack.put("ok", done.ok);
            if (!done.ok) ack.put("error", done.error);
            State.error = done.error;
            if (done.ok && !done.replay) requestScan(); // it checks what is allowed now
            announcePending();
        }
        send(s, ack);
        publish();
    }

    /** Every change the hub can ask for. Nothing is saved here: Once commits it with the ack. */
    private void change(String cmd, JSONObject m, Map<String, Object> changes) throws JSONException, IOException {
        switch (cmd) {
            case "set_folders": {
                JSONObject args = m.getJSONObject("args");
                List<String> added = Folders.stage(this, args.getJSONArray("folders"), args.getInt("baseRevision"), changes);
                if (!added.isEmpty()) changes.put("announce", "Folder selected remotely: " + String.join(", ", added));
                break;
            }
            case "set_uploads": {
                JSONObject args = m.getJSONObject("args");
                // an old "month" must not be silently ignored: it would leave another choice in force
                if (args.has("month")) throw new IOException("month is no longer supported: send selection");
                if (!args.has("enabled") && !args.has("selection")) throw new IOException("send enabled, selection or both");
                List<String> said = new ArrayList<>();
                if (args.has("selection")) {
                    Selection next = Config.parseSelection(args.getJSONObject("selection"));
                    int revision = Config.selectionRevision(this);
                    String problem = Selection.problem(next, Folders.paths(this), revision, args.getInt("baseRevision"));
                    if (problem != null) throw new IOException(problem);
                    Config.stage(next, revision, changes);
                    said.add("Upload selection changed remotely: " + next.describe());
                }
                if (args.has("enabled")) {
                    boolean on = args.getBoolean("enabled");
                    changes.put("uploads", on);
                    if (on) said.add("Uploads turned on remotely");
                }
                if (!said.isEmpty()) changes.put("announce", String.join(". ", said));
                break;
            }
            case "pause": changes.put("paused", true); break;
            case "resume": changes.put("paused", false); break;
            case "scan": break;
            default: throw new IOException("unknown command: " + cmd);
        }
    }

    /** A remote choice must never happen silently, even if the app dies right after saving it. */
    private void announcePending() {
        String text = Config.prefs(this).getString("announce", "");
        if (text.isEmpty()) return;
        Notification.Builder b = Build.VERSION.SDK_INT >= 26 ? new Notification.Builder(this, FOLDER_CHANNEL) : new Notification.Builder(this);
        getSystemService(NotificationManager.class).notify(2, b.setSmallIcon(android.R.drawable.stat_sys_warning)
                .setContentTitle("Jana Backups settings changed").setContentText(text)
                .setStyle(new Notification.BigTextStyle().bigText(text))
                .setContentIntent(PendingIntent.getActivity(this, 0, new Intent(this, HomeActivity.class), PendingIntent.FLAG_IMMUTABLE))
                .build());
        Config.prefs(this).edit().remove("announce").apply();
    }

    private long followUpSeconds() {
        Inventory.Report r = Inventory.report;
        if (!r.phase.equals("done")) return 0; // stopped or failed checks have their own retry
        int gallery = 0, server = 0, second = 0;
        for (Cleanup.Photo p : r.photos) {
            if (p.why == Cleanup.Why.WAITING_GALLERY) gallery++;
            else if (p.why == Cleanup.Why.VERIFYING || p.why == Cleanup.Why.RECHECKING) server++;
            else if (Cleanup.inProgress(p.why)) second++;
        }
        long now = android.os.SystemClock.elapsedRealtime();
        long wait = followUp.delay(gallery, server, second, now);
        Inventory.slow = followUp.slow(now);
        return wait;
    }

    private void send(WebSocket s, JSONObject message) {
        sender.execute(() -> {
            try { s.send(message.toString()); }
            catch (IOException e) { s.close(); }
        });
    }

    private void publish() {
        if (!running) return;
        getSystemService(NotificationManager.class).notify(1, notification());
        WebSocket s = socket;
        if (s == null || !welcomed) return;
        try { send(s, State.status(this)); }
        catch (JSONException e) { Log.e(TAG, "status", e); }
    }

    private Notification notification() {
        Notification.Builder b = Build.VERSION.SDK_INT >= 26 ? new Notification.Builder(this, CHANNEL) : new Notification.Builder(this);
        String text = (Config.paused(this) ? "paused · " : "") + State.connection;
        Inventory.Report r = Inventory.report;
        if (r.phase.equals("uploading")) text += " · uploading " + r.uploaded + "/" + r.toUpload
                + (r.currentSize > 0 ? " · " + r.currentSent * 100 / r.currentSize + "% of this file" : "");
        if (r.phase.equals("hashing")) text += " · reading " + r.hashed + "/" + r.total;
        return b.setSmallIcon(R.drawable.ic_notification).setContentTitle("Jana Backups is on")
                .setContentText(text).setOngoing(true).setOnlyAlertOnce(true)
                .setContentIntent(PendingIntent.getActivity(this, 0, new Intent(this, HomeActivity.class), PendingIntent.FLAG_IMMUTABLE))
                .build();
    }

    @Override public void onDestroy() {
        running = false;
        getSystemService(ConnectivityManager.class).unregisterNetworkCallback(networkCallback);
        getContentResolver().unregisterContentObserver(mediaObserver);
        main.removeCallbacks(scanNewMedia);
        if (settling.isHeld()) settling.release();
        WebSocket s = socket;
        if (s != null) s.close();
        link.interrupt();
        scanner.shutdownNow();
        sender.shutdownNow();
        State.connection = "not connected";
        super.onDestroy();
    }

    @Override public IBinder onBind(Intent intent) { return null; }
}
