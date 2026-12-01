package fr.intrane.mediabackup;

import android.content.Context;
import android.content.Intent;
import android.content.IntentFilter;
import android.os.BatteryManager;
import android.media.ExifInterface;
import android.media.MediaMetadataRetriever;
import org.json.JSONArray;
import org.json.JSONException;
import org.json.JSONObject;
import java.io.*;
import java.net.HttpURLConnection;
import java.net.URL;
import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;
import java.security.NoSuchAlgorithmException;
import java.text.ParsePosition;
import java.text.SimpleDateFormat;
import java.util.*;
import javax.net.ssl.HttpsURLConnection;

/**
 * Finds the media in the chosen folders, hashes it, asks the hub what it already has and,
 * when uploads are on, sends what is missing. Files are read, never changed or deleted.
 */
final class Inventory {
    private static final int BATCH = 200;
    private static final long UPLOAD_SESSION = 20 * 60 * 1000L; // then rescan, so new photos jump the queue

    /** NOW: nothing left to do. CONTINUE: more to upload. LATER: the hub is busy. RETRY: something failed. */
    enum Next { NOTHING, CONTINUE, LATER, RETRY }

    static final class Item {
        final File file;
        final int folder;
        final long size, mtime;
        HashCache.Entry info; // null until hashed
        Core.Backup state = Core.Backup.UNCHECKED;
        final Map<String, Long> copies = new HashMap<>(); // replica name to when it reread this file
        Item(File file, int folder) { this.file = file; this.folder = folder; size = file.length(); mtime = file.lastModified(); }
    }

    /** Immutable once published. */
    static final class FolderReport {
        final String path, label, error;
        final Core.Summary summary = new Core.Summary();
        int ignored;
        FolderReport(String path, String label, String error) { this.path = path; this.label = label; this.error = error; }
        /** Never 100 when something could not be read: skipped files are not in the totals. */
        int percent() { return error.isEmpty() ? summary.total.percent() : Math.min(99, summary.total.percent()); }
    }

    static final class Report {
        final List<FolderReport> folders = new ArrayList<>();
        final String phase, error;
        final int hashed, total, revision;
        int uploaded, toUpload, quarantined, rejected;
        String uploadNote = "";
        /** Other disks the hub reports on: name to when it was last looked at; 0 is no usable report. */
        final TreeMap<String, Long> replicas = new TreeMap<>();
        final Set<String> noVideos = new TreeSet<>(); // of those, the disks that are not sent videos
        final List<Cleanup.Photo> photos = new ArrayList<>(); // for the basic view; never sent anywhere
        String currentName = ""; // the file being uploaded
        long currentSent, currentSize;
        final long at = System.currentTimeMillis();
        Report(String phase, String error, int hashed, int total, int revision) {
            this.phase = phase; this.error = error; this.hashed = hashed; this.total = total; this.revision = revision;
        }
    }

    static volatile Report report = new Report("not scanned", "", 0, 0, -1);
    /** The last check that finished: what the basic view trusts while the next one runs. */
    static volatile Report lastDone;
    /** Contents the server has verified since this process started: to tell a recheck from a first check. */
    private static final Set<String> onceVerified = java.util.concurrent.ConcurrentHashMap.newKeySet();
    /** Wall clock of the next automatic follow-up (0: none), and whether the wait is unusually long. */
    static volatile long nextCheckAt;
    static volatile boolean slow;

    private final Context context;
    private final Runnable changed;
    private final List<Item> items = new ArrayList<>();
    private final List<String[]> chosen = new ArrayList<>(); // path, label, error
    private int[] ignored;
    private int revision, hashed, uploaded, toUpload, quarantined, rejected;
    private String uploadNote = "";
    private Item current;
    private final TreeMap<String, Long> replicas = new TreeMap<>();
    private final Set<String> noVideos = new TreeSet<>();
    private long currentSent;
    private long lastPublish;

    Inventory(Context context, Runnable changed) { this.context = context; this.changed = changed; }

    Next run(HashCache cache) {
        revision = Folders.revision(context);
        try {
            find();
            Set<String> seen = new HashSet<>();
            publish("hashing", "", true);
            for (Item i : items) {
                String stop = stopReason();
                if (stop != null) { publish("stopped: " + stop, "", true); return Next.NOTHING; }
                seen.add(i.file.getPath());
                try { i.info = describe(cache, i); }
                catch (IOException e) { chosen.get(i.folder)[2] = "some files could not be read: " + e.getMessage(); }
                hashed++;
                publish("hashing", "", false);
            }
            boolean complete = true;
            for (String[] f : chosen) if (!f[2].isEmpty()) complete = false;
            if (complete) cache.keepOnly(seen);
            return check();
        } catch (IOException | JSONException | RuntimeException e) {
            publish("failed", String.valueOf(e.getMessage()), true);
            return Next.RETRY;
        }
    }

    private String stopReason() {
        if (!Config.enabled(context)) return "backup is off";
        if (Config.paused(context)) return "paused";
        if (Folders.revision(context) != revision) return "folders changed";
        return Thread.currentThread().isInterrupted() ? "interrupted" : null;
    }

    private void find() throws JSONException {
        JSONArray folders = Folders.list(context);
        ignored = new int[folders.length()];
        for (int n = 0; n < folders.length(); n++) {
            JSONObject f = folders.getJSONObject(n);
            String[] c = {f.getString("path"), f.getString("namespace"), ""};
            chosen.add(c);
            try { walk(Config.resolveFolder(c[0]), n, 0); }
            catch (IOException e) { c[2] = e.getMessage(); }
        }
        // newest first across all folders (by modification time until the capture date is read)
        items.sort((a, b) -> Long.compare(b.mtime, a.mtime));
    }

    private void walk(File dir, int folder, int depth) throws IOException {
        File[] all = dir.listFiles();
        if (all == null) throw new IOException(dir.isDirectory() ? "cannot read folder (storage permission?)" : "folder not found");
        for (File f : all) {
            if (f.getName().startsWith(".") || Folders.isLink(f)) continue; // thumbnails, trash, partial downloads
            if (f.isDirectory()) {
                if (depth >= 8) throw new IOException("folders nested too deeply");
                walk(f, folder, depth + 1);
            } else if (f.isFile() && f.length() > 0) {
                if (Core.isMedia(f.getName())) items.add(new Item(f, folder));
                else ignored[folder]++;
            }
        }
    }

    private HashCache.Entry describe(HashCache cache, Item i) throws IOException {
        HashCache.Entry e = cache.get(i.file.getPath(), i.size, i.mtime);
        if (e != null) return e;
        String sha = sha256(i.file);
        long now = System.currentTimeMillis(), taken = metadataDate(i.file);
        String source = "metadata";
        if (!Core.plausible(taken, now)) { taken = Core.dateFromName(i.file.getName(), now); source = "name"; }
        if (taken == 0) { taken = i.mtime; source = "mtime"; } // uncertain: copies and edits reset it
        if (i.file.length() != i.size || i.file.lastModified() != i.mtime) throw new IOException("file changed while reading");
        e = new HashCache.Entry(sha, taken, source);
        cache.put(i.file.getPath(), i.size, i.mtime, e);
        return e;
    }

    /** Capture date from the file itself, or 0. */
    private static long metadataDate(File file) {
        String ext = Core.extension(file.getName());
        try {
            if (ext.equals("jpg") || ext.equals("jpeg") || ext.equals("heic") || ext.equals("png") || ext.equals("webp")) {
                ExifInterface x = new ExifInterface(file.getPath());
                String s = x.getAttribute(ExifInterface.TAG_DATETIME_ORIGINAL); // local time, no zone
                return s == null ? 0 : parse("yyyy:MM:dd HH:mm:ss", s, TimeZone.getDefault());
            }
            if (ext.equals("mp4") || ext.equals("mov") || ext.equals("3gp") || ext.equals("mkv")) {
                MediaMetadataRetriever r = new MediaMetadataRetriever();
                try {
                    r.setDataSource(file.getPath());
                    String s = r.extractMetadata(MediaMetadataRetriever.METADATA_KEY_DATE); // UTC
                    return s == null ? 0 : parse("yyyyMMdd'T'HHmmss", s, TimeZone.getTimeZone("UTC"));
                } finally { r.release(); }
            }
        } catch (IOException | RuntimeException ignored) { } // damaged metadata: fall back to the name
        return 0;
    }

    private static long parse(String pattern, String s, TimeZone zone) {
        SimpleDateFormat f = new SimpleDateFormat(pattern, Locale.US);
        f.setTimeZone(zone);
        Date d = f.parse(s, new ParsePosition(0));
        return d == null ? 0 : d.getTime();
    }

    private Next check() throws IOException, JSONException {
        List<Item> todo = new ArrayList<>();
        for (Item i : items) if (i.info != null) todo.add(i);
        todo.sort((a, b) -> Long.compare(b.info.taken, a.info.taken)); // the hub verifies in the order asked
        for (int from = 0; from < todo.size(); from += BATCH) {
            String stop = stopReason();
            if (stop == null) stop = Config.networkBlock(context);
            if (stop != null) { publish("stopped: " + stop, "", true); return Next.LATER; }
            publish("asking the hub", "", false);
            List<Item> batch = todo.subList(from, Math.min(todo.size(), from + BATCH));
            JSONArray ask = new JSONArray();
            for (Item i : batch) ask.put(new JSONObject().put("sha256", i.info.sha).put("size", i.size));
            JSONObject reply = post(new JSONObject().put("files", ask));
            JSONArray states = reply.getJSONArray("states");
            if (states.length() != batch.size()) throw new IOException("bad hub reply");
            for (int n = 0; n < batch.size(); n++) batch.get(n).state = Core.backup(states.getString(n));
            String disk = reply.optString("galleryDisk", "");
            if (Cleanup.useGalleryDisk(disk)) Config.prefs(context).edit().putString("galleryDisk", disk).apply();
            readCopies(batch, reply.optJSONArray("replicas")); // absent from older hubs
        }
        boolean again = todo.size() < items.size();
        // files the server is still working on are followed up by the service, see Core.FollowUp
        Next next = again ? Next.LATER : Next.NOTHING;
        if (Config.uploads(context)) next = upload(todo, next);
        current = null;
        publish("done", "", true);
        return next;
    }

    private void readCopies(List<Item> batch, JSONArray there) throws JSONException {
        for (int r = 0; there != null && r < there.length(); r++) {
            JSONObject o = there.getJSONObject(r);
            String name = o.getString("name");
            long checked = o.getLong("checkedAt");
            JSONArray at = o.optJSONArray("verifiedAt");
            if (checked > 0 && (at == null || at.length() != batch.size())) throw new JSONException("bad hub reply");
            replicas.put(name, checked);
            JSONArray skips = o.optJSONArray("skips"); // absent: everything is sent there
            noVideos.remove(name);
            for (int n = 0; skips != null && n < skips.length(); n++)
                if (skips.getString(n).equals("video")) noVideos.add(name);
            for (int n = 0; checked > 0 && n < batch.size(); n++) batch.get(n).copies.put(name, at.getLong(n));
        }
    }

    /** Newest first, one file at a time. Any interruption is resumed by a later run. */
    private Next upload(List<Item> newestFirst, Next otherwise) throws IOException {
        int chosenAt = Config.selectionRevision(context);
        Selection selection = Config.selection(context);
        List<Item> queue = new ArrayList<>();
        for (Item i : newestFirst)
            if ((i.state == Core.Backup.UNKNOWN || i.state == Core.Backup.BROKEN)
                    && selection.includes(chosen.get(i.folder)[0], Core.month(i.info.taken))) queue.add(i);
        toUpload = queue.size();
        if (queue.isEmpty()) return otherwise;
        Transfer transfer = new Transfer(Config.checkedServer(Config.server(context)), Config.token(context), Config.pin(context));
        long end = System.currentTimeMillis() + UPLOAD_SESSION;
        for (Item i : queue) {
            current = null;
            if (System.currentTimeMillis() > end || Config.selectionRevision(context) != chosenAt) return Next.CONTINUE;
            Transfer.Source source = new Transfer.Source(i.file, i.info.sha, i.size, i.mtime,
                    chosen.get(i.folder)[1], Core.month(i.info.taken));
            try {
                current = i;
                currentSent = 0;
                publish("uploading", "", true);
                switch (transfer.send(source, new Transfer.Control() {
                    private long last = System.currentTimeMillis();
                    @Override public String stopReason() {
                        if (System.currentTimeMillis() > end) return "session over";
                        if (Config.selectionRevision(context) != chosenAt) return "selection changed";
                        return uploadStopReason();
                    }
                    @Override public void at(long offset) {
                        currentSent = offset;
                        publish("uploading", "", false);
                    }
                    @Override public void sent(int bytes) {
                        try { Thread.sleep(Core.pace(bytes, System.currentTimeMillis() - last)); }
                        catch (InterruptedException e) { Thread.currentThread().interrupt(); }
                        last = System.currentTimeMillis();
                        publish("uploading", "", false);
                    }
                })) {
                    case STORED: i.state = Core.Backup.VERIFIED; uploaded++; break;
                    case PENDING: i.state = Core.Backup.PENDING; uploaded++; break;
                    case WAIT: i.state = Core.Backup.INDEXED; otherwise = Next.LATER; break;
                    case QUARANTINED: quarantined++; break;
                    case REJECTED: rejected++; break;
                    case CHANGED: otherwise = Next.LATER; break;
                }
            } catch (Transfer.Stopped e) {
                // start again at once: what was sent is kept, and the queue follows the new choice
                if (e.getMessage().equals("session over") || e.getMessage().equals("selection changed")) return Next.CONTINUE;
                uploadNote = "paused: " + e.getMessage();
                return Next.LATER;
            } catch (Transfer.Refused e) {
                uploadNote = e.getMessage();
                return Next.LATER;
            } catch (IOException e) { // network or hub trouble: the hub keeps what it has
                uploadNote = "interrupted, will resume: " + e.getMessage();
                return Next.RETRY;
            }
        }
        return otherwise;
    }

    private String uploadStopReason() {
        String stop = stopReason();
        if (stop == null && !Config.uploads(context)) stop = "uploads are off";
        if (stop == null) stop = Config.networkBlock(context);
        if (stop != null) return stop;
        Intent battery = context.registerReceiver(null, new IntentFilter(Intent.ACTION_BATTERY_CHANGED));
        int percent = -1;
        boolean charging = false;
        if (battery != null) {
            int level = battery.getIntExtra(BatteryManager.EXTRA_LEVEL, -1), scale = battery.getIntExtra(BatteryManager.EXTRA_SCALE, -1);
            if (level >= 0 && scale > 0) percent = level * 100 / scale;
            charging = battery.getIntExtra(BatteryManager.EXTRA_PLUGGED, 0) != 0;
        }
        return Core.gentleBlock(percent, charging);
    }

    private JSONObject post(JSONObject body) throws IOException, JSONException {
        URL url = new URL(Config.checkedServer(Config.server(context)) + "/v1/check");
        HttpsURLConnection c = (HttpsURLConnection) url.openConnection();
        String pin = Config.pin(context);
        if (!pin.isEmpty()) {
            c.setSSLSocketFactory(Tls.pinned(pin));
            c.setHostnameVerifier((host, session) -> true); // the exact certificate is the identity
        }
        c.setInstanceFollowRedirects(false); // never forward the token elsewhere
        c.setConnectTimeout(15000);
        c.setReadTimeout(60000);
        c.setRequestMethod("POST");
        c.setRequestProperty("Authorization", "Bearer " + Config.token(context));
        byte[] data = body.toString().getBytes(StandardCharsets.UTF_8);
        try {
            c.setDoOutput(true);
            c.setFixedLengthStreamingMode(data.length);
            try (OutputStream o = c.getOutputStream()) { o.write(data); }
            int code = c.getResponseCode();
            if (code == HttpURLConnection.HTTP_UNAVAILABLE) throw new IOException("the server's storage is unavailable");
            if (code != HttpURLConnection.HTTP_OK) throw new IOException("hub answered " + code);
            try (InputStream in = c.getInputStream()) {
                ByteArrayOutputStream o = new ByteArrayOutputStream();
                byte[] b = new byte[4096];
                for (int n = in.read(b); n > 0 && o.size() < 100000; n = in.read(b)) o.write(b, 0, n);
                return new JSONObject(o.toString("UTF-8"));
            }
        } finally {
            c.disconnect();
        }
    }

    private String sha256(File f) throws IOException {
        try (InputStream in = new FileInputStream(f)) {
            MessageDigest d = MessageDigest.getInstance("SHA-256");
            byte[] b = new byte[64 * 1024];
            for (int n = in.read(b); n > 0; n = in.read(b)) {
                d.update(b, 0, n);
                if (stopReason() != null) throw new IOException("stopped"); // large videos must not delay a pause
            }
            StringBuilder s = new StringBuilder();
            for (byte x : d.digest()) s.append(String.format("%02x", x & 0xff));
            return s.toString();
        } catch (NoSuchAlgorithmException e) { throw new IOException(e); }
    }

    private void publish(String phase, String error, boolean force) {
        long now = System.currentTimeMillis();
        if (!force && now - lastPublish < 3000) return;
        lastPublish = now;
        Report r = new Report(phase, error, hashed, items.size(), revision);
        r.uploaded = uploaded; r.toUpload = toUpload; r.quarantined = quarantined; r.rejected = rejected;
        r.uploadNote = uploadNote;
        r.replicas.putAll(replicas);
        r.noVideos.addAll(noVideos);
        if (current != null && phase.equals("uploading")) {
            r.currentName = current.file.getName();
            r.currentSent = currentSent;
            r.currentSize = current.size;
        }
        for (int n = 0; n < chosen.size(); n++) {
            FolderReport f = new FolderReport(chosen.get(n)[0], chosen.get(n)[1], chosen.get(n)[2]);
            f.ignored = ignored[n];
            r.folders.add(f);
        }
        for (Item i : items) {
            // an unhashed file has no capture date yet: group it by modification time
            long taken = i.info == null ? i.mtime : i.info.taken;
            r.folders.get(i.folder).summary.add(Core.month(taken), i.size, i.state,
                    i.info != null && i.info.source.equals("mtime"), i.copies);
            if (i.info != null && i.state == Core.Backup.VERIFIED) onceVerified.add(i.info.sha);
            r.photos.add(new Cleanup.Photo(i.file.getPath(), Core.month(taken), i.info == null ? null : i.info.sha,
                    i.size, i.mtime, i.info != null && i.info.source.equals("mtime"),
                    Cleanup.why(i.state, i.copies, replicas, i.info != null && onceVerified.contains(i.info.sha),
                            Core.isVideo(i.file.getPath()), noVideos), i.copies));
        }
        report = r;
        if (phase.equals("done")) lastDone = r;
        changed.run();
    }
}
