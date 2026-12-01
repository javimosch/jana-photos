package fr.intrane.mediabackup;

import java.io.*;
import java.net.HttpURLConnection;
import java.net.URL;
import java.net.URLEncoder;
import java.nio.charset.StandardCharsets;
import java.util.regex.Matcher;
import java.util.regex.Pattern;
import javax.net.ssl.HostnameVerifier;
import javax.net.ssl.HttpsURLConnection;
import javax.net.ssl.SSLSocketFactory;

/**
 * Uploads one file. The phone keeps no upload state: every time, it asks the hub how far
 * it got, so any interruption on either side is handled by starting this again.
 * No Android here: app/test runs it against a real hub.
 */
final class Transfer {
    static final int CHUNK = 512 * 1024;

    enum Outcome {
        STORED,      // the gallery holds a verified copy: backed up
        PENDING,     // the hub has it, waiting to be imported: not backed up yet
        WAIT,        // the hub is verifying a copy it already lists
        QUARANTINED, // it kept arriving wrong; the hub set it aside
        CHANGED,     // the file changed or disappeared: the next scan sees the new one
        REJECTED     // the hub will never accept this file as described
    }

    interface Control {
        /** Why to stop now, or null. Asked before every chunk. */
        String stopReason();
        /** Where the hub says this file stands: also after resuming. */
        default void at(long offset) { }
        /** Called after each chunk that was sent. */
        void sent(int bytes);
    }

    static final class Stopped extends IOException {
        Stopped(String why) { super(why); }
    }

    /** Nothing can be uploaded now: off on the hub, out of space, or its disk is missing. */
    static final class Refused extends IOException {
        Refused(String why) { super(why); }
    }

    static final class Source {
        final File file;
        final String sha, label, month;
        final long size, mtime; // as they were when the file was hashed; mtime in ms
        Source(File file, String sha, long size, long mtime, String label, String month) {
            this.file = file; this.sha = sha; this.size = size; this.mtime = mtime; this.label = label; this.month = month;
        }
        boolean unchanged() { return file.isFile() && file.length() == size && file.lastModified() == mtime; }
    }

    private static final Pattern STATE = Pattern.compile("\"state\"\\s*:\\s*\"([a-z]+)\"");
    private static final Pattern OFFSET = Pattern.compile("\"offset\"\\s*:\\s*(\\d{1,18})");

    private static final class Reply {
        final String state;
        final long offset;
        Reply(String state, long offset) { this.state = state; this.offset = offset; }
    }

    private final URL server;
    private final String token;

    // one of each per Transfer: a new factory per request would stop connections being reused
    private final SSLSocketFactory factory;
    private final HostnameVerifier anyName = (host, session) -> true; // the exact certificate is the identity

    Transfer(URL server, String token, String pin) throws IOException {
        this.server = server; this.token = token;
        factory = pin.isEmpty() ? null : Tls.pinned(pin);
    }

    /** Throws Stopped, Refused, or IOException for anything worth retrying later. */
    Outcome send(Source s, Control control) throws IOException {
        if (!s.unchanged()) return Outcome.CHANGED;
        String query = "sha256=" + s.sha + "&size=" + s.size + "&mtime=" + (s.mtime / 1000) + "&ns=" + enc(s.label)
                + "&month=" + enc(s.month) + "&name=" + enc(s.file.getName());
        byte[] buf = new byte[CHUNK];
        int stuck = 0, restarts = 0;
        try {
            Reply r = request(query, null, 0);
            while (true) {
                switch (r.state) {
                    case "done": return Outcome.STORED;
                    case "pending": return Outcome.PENDING;
                    case "wait": return Outcome.WAIT;
                    case "quarantined": return Outcome.QUARANTINED;
                    case "restart":
                        if (++restarts > 3) return Outcome.QUARANTINED;
                        r = request(query, null, 0);
                        continue;
                    case "send": break;
                    default: throw new IOException("bad hub reply");
                }
                control.at(r.offset);
                String stop = control.stopReason();
                if (stop != null) throw new Stopped(stop);
                if (r.offset < 0 || r.offset >= s.size) throw new IOException("bad offset from the hub");
                int n = (int) Math.min(CHUNK, s.size - r.offset);
                try (RandomAccessFile in = new RandomAccessFile(s.file, "r")) {
                    in.seek(r.offset);
                    in.readFully(buf, 0, n);
                } catch (IOException e) { return Outcome.CHANGED; }
                if (!s.unchanged()) return Outcome.CHANGED; // never mix old and new bytes
                Reply next = request(query + "&offset=" + r.offset, buf, n);
                control.sent(n);
                if (next.state.equals("send") && next.offset <= r.offset) {
                    if (++stuck > 3) throw new IOException("upload is not advancing");
                } else stuck = 0;
                r = next;
            }
        } catch (Rejected e) { return Outcome.REJECTED; }
    }

    private static final class Rejected extends IOException { }

    private Reply request(String query, byte[] body, int length) throws IOException {
        HttpURLConnection c = (HttpURLConnection) new URL(server + "/v1/upload?" + query).openConnection();
        if (c instanceof HttpsURLConnection && factory != null) {
            ((HttpsURLConnection) c).setSSLSocketFactory(factory);
            ((HttpsURLConnection) c).setHostnameVerifier(anyName);
        }
        c.setInstanceFollowRedirects(false); // never forward the token elsewhere
        c.setConnectTimeout(15000);
        c.setReadTimeout(10 * 60 * 1000); // after the last chunk the hub rehashes the whole file
        c.setRequestProperty("Authorization", "Bearer " + token);
        try {
            if (body != null) {
                c.setRequestMethod("PUT");
                c.setDoOutput(true);
                c.setFixedLengthStreamingMode(length);
                try (OutputStream o = c.getOutputStream()) { o.write(body, 0, length); }
            }
            int code = c.getResponseCode();
            if (code == 403) throw new Refused("uploads are not enabled on the hub");
            if (code == 507) throw new Refused("the server is out of space");
            if (code == 503) throw new Refused("the server's storage is unavailable");
            if (code == 400 || code == 413) throw new Rejected();
            if (code != 200 && code != 409) throw new IOException("hub answered " + code);
            try (InputStream in = code == 200 ? c.getInputStream() : c.getErrorStream()) {
                ByteArrayOutputStream o = new ByteArrayOutputStream();
                byte[] b = new byte[512];
                for (int n = in.read(b); n > 0 && o.size() < 4096; n = in.read(b)) o.write(b, 0, n);
                String text = new String(o.toByteArray(), StandardCharsets.UTF_8);
                Matcher state = STATE.matcher(text), offset = OFFSET.matcher(text);
                if (!state.find() || !offset.find()) throw new IOException("bad hub reply");
                return new Reply(state.group(1), Long.parseLong(offset.group(1)));
            }
        } finally {
            // no disconnect(): that would close the connection the next chunk can reuse
        }
    }

    private static String enc(String s) throws UnsupportedEncodingException { return URLEncoder.encode(s, "UTF-8"); }
}
