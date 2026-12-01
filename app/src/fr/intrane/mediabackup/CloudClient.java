package fr.intrane.mediabackup;

import android.content.Context;
import org.json.JSONArray;
import org.json.JSONException;
import org.json.JSONObject;
import java.io.ByteArrayOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.io.OutputStream;
import java.net.URL;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.Collection;
import java.util.List;
import javax.net.ssl.HostnameVerifier;
import javax.net.ssl.HttpsURLConnection;
import javax.net.ssl.SSLSocketFactory;

/** The requests of the Backups tab: reading, and moving to Trash or back. Nothing is stored on the phone. */
final class CloudClient {
    static final class Refused extends IOException {
        final int status; // 0: not sent
        Refused(int status, String message) { super(message); this.status = status; }
    }

    // one factory per pin, so that connections are reused instead of a new handshake for every picture
    private static String factoryPin;
    private static SSLSocketFactory factory;
    private static final HostnameVerifier PINNED = (host, session) -> true; // the exact certificate is the identity

    private static synchronized SSLSocketFactory factory(String pin) throws IOException {
        if (!pin.equals(factoryPin)) {
            factory = Tls.pinned(pin);
            factoryPin = pin;
        }
        return factory;
    }

    /** The reply body, at most most bytes; from >= 0 asks for that part only. */
    static byte[] get(Context c, String path, long from, int length, int most) throws IOException {
        return request(c, path, null, from, length, most);
    }

    /** json != null: a POST with that body. */
    private static byte[] request(Context c, String path, byte[] json, long from, int length, int most) throws IOException {
        String blocked = !Config.enabled(c) ? "Backup is turned off on this phone." : Config.networkBlock(c) != null
                ? "Not available on this connection: " + Config.networkBlock(c) : null;
        if (blocked != null) throw new Refused(0, blocked);
        for (int tries = 0; ; tries++) {
            HttpsURLConnection h = (HttpsURLConnection) new URL(Config.checkedServer(Config.server(c)) + path).openConnection();
            String pin = Config.pin(c);
            if (!pin.isEmpty()) {
                h.setSSLSocketFactory(factory(pin));
                h.setHostnameVerifier(PINNED);
            }
            h.setInstanceFollowRedirects(false);
            h.setConnectTimeout(15000);
            h.setReadTimeout(70000);
            h.setRequestProperty("Authorization", "Bearer " + Config.token(c));
            if (from >= 0) h.setRequestProperty("Range", "bytes=" + from + "-" + (from + length - 1));
            if (json != null) { // asking twice does no harm: trashing or restoring again changes nothing
                h.setRequestMethod("POST");
                h.setRequestProperty("Content-Type", "application/json");
                h.setDoOutput(true);
                h.setFixedLengthStreamingMode(json.length);
                try (OutputStream out = h.getOutputStream()) { out.write(json); }
            }
            int status = h.getResponseCode();
            if (status == 429 && tries < 4) { // the hub limits how much one phone asks at once
                drain(h);
                try { Thread.sleep(300L << tries); } catch (InterruptedException e) { throw new IOException(e); }
                continue;
            }
            if (status != (from >= 0 ? 206 : 200)) {
                drain(h);
                throw new Refused(status, status == 409 ? "The server refused: it may be kept elsewhere, or already being deleted." : status == 400 ? "The server refused: refresh and try again." : status == 404 ? "Not found on the server." : status == 403
                        ? "This phone’s account can’t see the gallery." : status == 429 ? "The server is busy. Try again."
                        : status == 401 ? "The server doesn’t know this phone." : "The gallery can’t be reached right now.");
            }
            try (InputStream in = h.getInputStream()) { // reading to the end lets the connection be used again
                ByteArrayOutputStream all = new ByteArrayOutputStream(Math.max(32, Math.min(most, h.getContentLength())));
                byte[] b = new byte[64 * 1024];
                for (int n = in.read(b); n >= 0; n = in.read(b)) {
                    if (all.size() + n > most) throw new IOException("the answer is too large");
                    all.write(b, 0, n);
                }
                return all.toByteArray();
            }
        }
    }

    private static void drain(HttpsURLConnection h) {
        try (InputStream in = h.getErrorStream()) {
            if (in != null) { byte[] b = new byte[1024]; while (in.read(b) >= 0) { /* discard */ } }
        } catch (IOException ignored) { }
    }

    static final class Page {
        final List<Cloud.Item> items = new ArrayList<>();
        String next, mine;
        int total, trash; // trash: items in Trash, -1 if the server has none
    }

    static Page list(Context c, String query) throws IOException {
        try {
            JSONObject o = json(get(c, "/v1/cloud/list?" + query, -1, 0, 1 << 20));
            Page p = new Page();
            p.next = o.getString("next");
            p.mine = o.getString("mine");
            p.total = o.getInt("total");
            p.trash = o.optInt("trash", -1);
            items(o, p.items);
            return p;
        } catch (JSONException e) {
            throw new IOException("The server’s list could not be understood.");
        }
    }

    static final class Trash {
        final List<Cloud.Item> items = new ArrayList<>();
        int total, kept;
        long bytes;
    }

    static Trash trash(Context c) throws IOException {
        try {
            JSONObject o = json(get(c, "/v1/cloud/trash", -1, 0, 2 << 20));
            Trash t = new Trash();
            t.total = o.getInt("total");
            t.kept = o.getInt("kept");
            t.bytes = o.getLong("bytes");
            items(o, t.items);
            return t;
        } catch (JSONException e) {
            throw new IOException("The server’s list could not be understood.");
        }
    }

    /** Moves up to Cloud.AT_ONCE items to Trash, or back. Returns how many changed. */
    static int change(Context c, boolean restore, List<Cloud.Item> items) throws IOException {
        try {
            JSONArray list = new JSONArray();
            for (Cloud.Item i : items) list.put(new JSONObject().put("sha", i.sha).put("place", i.place));
            byte[] body = new JSONObject().put("items", list).toString().getBytes(StandardCharsets.UTF_8);
            return json(request(c, "/v1/cloud/" + (restore ? "restore" : "trash"), body, -1, 0, 4096)).getInt("changed");
        } catch (JSONException e) {
            throw new IOException("The server’s answer could not be understood.");
        }
    }

    /** null: this server has no permanent removal. */
    static Purge.State purge(Context c) throws IOException {
        byte[] reply;
        try {
            reply = get(c, "/v1/purge", -1, 0, 4 << 20);
        } catch (Refused e) {
            if (e.status == 404) return null;
            throw e;
        }
        try {
            JSONObject o = json(reply);
            Purge.State out = new Purge.State();
            out.canDelete = o.getBoolean("canDelete");
            out.graceSeconds = o.getLong("graceSeconds");
            strings(o.getJSONArray("disks"), out.disks);
            strings(o.getJSONArray("waiting"), out.waiting);
            JSONArray items = o.getJSONArray("items");
            for (int i = 0; i < items.length(); i++) {
                JSONObject x = items.getJSONObject(i);
                String sha = x.getString("sha");
                if (!sha.matches("[0-9a-f]{64}")) throw new JSONException("not a content");
                List<Purge.Disk> disks = new ArrayList<>();
                JSONArray ds = x.getJSONArray("disks");
                for (int n = 0; n < ds.length(); n++) {
                    JSONObject d = ds.getJSONObject(n);
                    disks.add(new Purge.Disk(d.getString("disk"), d.getString("state"), d.getString("detail")));
                }
                out.items.add(new Purge.Item(sha, x.getLong("size"), x.getString("name"), x.getBoolean("video"), x.getBoolean("cancellable"),
                        x.getBoolean("phoneReady"), x.getBoolean("phoneDone"), x.getBoolean("galleryOk"), x.getLong("publishAt"), disks));
            }
            return out;
        } catch (JSONException e) {
            throw new IOException("The server’s answer could not be understood.");
        }
    }

    private static void strings(JSONArray from, List<String> into) throws JSONException {
        for (int i = 0; i < from.length(); i++) into.add(from.getString(i));
    }

    /** action: "" to ask for permanent removal, "/cancel", or "/phone" to say it was deleted here. */
    static void purgeSend(Context c, String action, Collection<String> shas) throws IOException {
        try {
            JSONObject body = new JSONObject().put("shas", new JSONArray(new ArrayList<>(shas)));
            if (action.isEmpty()) body.put("confirm", "delete");
            request(c, "/v1/purge" + action, body.toString().getBytes(StandardCharsets.UTF_8), -1, 0, 4096);
        } catch (JSONException e) {
            throw new IOException("The server’s answer could not be understood.");
        }
    }

    private static JSONObject json(byte[] b) throws JSONException {
        return new JSONObject(new String(b, StandardCharsets.UTF_8));
    }

    private static void items(JSONObject o, List<Cloud.Item> into) throws JSONException {
        JSONArray items = o.getJSONArray("items");
        for (int i = 0; i < items.length(); i++) {
            JSONObject x = items.getJSONObject(i);
            String sha = x.getString("sha");
            if (!sha.matches("[0-9a-f]{64}")) throw new JSONException("not a content");
            into.add(new Cloud.Item(sha, x.getLong("size"), x.getString("month"), x.getString("date"),
                    x.getString("name"), x.getBoolean("video"), x.getString("owner"), x.getString("place")));
        }
    }
}
