package fr.intrane.mediabackup;

import java.io.UnsupportedEncodingException;
import java.net.URI;
import java.net.URISyntaxException;
import java.net.URLDecoder;
import java.util.*;

/**
 * The link in the gallery's setup code. Pure Java. Anyone can make such a link, so
 * it is read strictly, and it only ever proposes: the app asks before connecting.
 *
 * janabackups://setup?v=1&server=https://host:port&pin=<sha256>&code=<one-time>
 */
final class SetupLink {
    final String server, host, pin, code;

    private SetupLink(String server, String host, String pin, String code) {
        this.server = server; this.host = host; this.pin = pin; this.code = code;
    }

    /** The end of the fingerprint, to compare with what the gallery page shows. */
    String pinEnd() { return pin.substring(56, 60) + " " + pin.substring(60); }

    static SetupLink parse(String text) {
        if (text == null || text.length() > 600) throw new IllegalArgumentException("not a setup link");
        try {
            URI u = new URI(text);
            if (!"janabackups".equals(u.getScheme()) || !"setup".equals(u.getRawAuthority())
                    || !(u.getRawPath() == null || u.getRawPath().isEmpty()) || u.getRawFragment() != null || u.getRawQuery() == null)
                throw new IllegalArgumentException("not a setup link");
            Map<String, String> q = new HashMap<>();
            for (String part : u.getRawQuery().split("&")) {
                int eq = part.indexOf('=');
                if (eq <= 0 || q.put(part.substring(0, eq), URLDecoder.decode(part.substring(eq + 1), "UTF-8")) != null)
                    throw new IllegalArgumentException("malformed setup link");
            }
            if (!q.keySet().equals(new HashSet<>(Arrays.asList("v", "server", "pin", "code"))))
                throw new IllegalArgumentException("malformed setup link");
            if (!"1".equals(q.get("v"))) throw new IllegalArgumentException("this setup link needs a newer app");
            String server = q.get("server"), pin = q.get("pin"), code = q.get("code");
            URI s = new URI(server);
            if (!"https".equals(s.getScheme()) || s.getHost() == null || s.getRawUserInfo() != null
                    || !(s.getRawPath() == null || s.getRawPath().isEmpty()) || s.getRawQuery() != null || s.getRawFragment() != null
                    || s.getPort() == 0 || s.getPort() > 65535 || !server.matches("[A-Za-z0-9.:/\\[\\]-]+"))
                throw new IllegalArgumentException("the server in this link is not a plain https address");
            if (!pin.matches("[0-9a-f]{64}") || !code.matches("[0-9a-f]{32}"))
                throw new IllegalArgumentException("malformed setup link");
            return new SetupLink(server, s.getHost() + (s.getPort() < 0 ? "" : ":" + s.getPort()), pin, code);
        } catch (URISyntaxException | UnsupportedEncodingException e) {
            throw new IllegalArgumentException("not a setup link");
        }
    }
}
