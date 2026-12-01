package fr.intrane.mediabackup;

import android.util.Base64;
import java.io.*;
import java.net.InetSocketAddress;
import java.net.Socket;
import java.net.URL;
import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;
import java.security.SecureRandom;
import javax.net.ssl.SSLParameters;
import javax.net.ssl.SSLSocket;
import javax.net.ssl.SSLSocketFactory;

/** The slice of RFC 6455 this app needs: a client exchanging small text messages. */
final class WebSocket implements Closeable {
    private static final int MAX_MESSAGE = 64 * 1024;
    private static final SecureRandom random = new SecureRandom();
    private final Socket socket;
    private final DataInputStream in;
    private final OutputStream out;

    WebSocket(URL server, String path, String token, String pin) throws IOException {
        String host = server.getHost();
        int port = server.getPort() > 0 ? server.getPort() : server.getDefaultPort();
        Socket s = new Socket();
        try {
            s.connect(new InetSocketAddress(host, port), 15000);
            s.setSoTimeout(15000); // bounds the TLS and WebSocket handshakes
            SSLSocketFactory factory = pin.isEmpty() ? (SSLSocketFactory) SSLSocketFactory.getDefault() : Tls.pinned(pin);
            SSLSocket ssl = (SSLSocket) factory.createSocket(s, host, port, true);
            if (pin.isEmpty()) {
                SSLParameters p = ssl.getSSLParameters();
                p.setEndpointIdentificationAlgorithm("HTTPS"); // raw SSLSocket does not check the host name by itself
                ssl.setSSLParameters(p);
            }
            ssl.startHandshake(); // the token is only sent after this has succeeded
            s = ssl;
        } catch (IOException e) {
            s.close();
            throw e;
        }
        socket = s;
        socket.setSoTimeout(90000); // the server pings every 30s
        in = new DataInputStream(new BufferedInputStream(socket.getInputStream()));
        out = socket.getOutputStream();
        boolean open = false;
        try {
            upgrade(server, path, token, host, port);
            open = true;
        } finally {
            if (!open) socket.close();
        }
    }

    private void upgrade(URL server, String path, String token, String host, int port) throws IOException {
        byte[] nonce = new byte[16];
        random.nextBytes(nonce);
        String key = Base64.encodeToString(nonce, Base64.NO_WRAP);
        if (token.contains("\r") || token.contains("\n")) throw new IOException("bad token");
        out.write(("GET " + server.getPath() + path + " HTTP/1.1\r\nHost: " + host + ":" + port
                + "\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: " + key
                + "\r\nSec-WebSocket-Version: 13\r\nAuthorization: Bearer " + token + "\r\n\r\n").getBytes(StandardCharsets.UTF_8));
        String status = line();
        if (!status.startsWith("HTTP/1.1 101")) throw new IOException("handshake refused: " + status);
        String want;
        try {
            want = Base64.encodeToString(MessageDigest.getInstance("SHA-1")
                    .digest((key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11").getBytes(StandardCharsets.US_ASCII)), Base64.NO_WRAP);
        } catch (Exception e) { throw new IOException(e); }
        boolean accepted = false;
        for (String h = line(); !h.isEmpty(); h = line()) {
            int c = h.indexOf(':');
            if (c > 0 && h.substring(0, c).equalsIgnoreCase("Sec-WebSocket-Accept")) accepted = h.substring(c + 1).trim().equals(want);
        }
        if (!accepted) throw new IOException("bad handshake reply");
    }

    private String line() throws IOException {
        StringBuilder b = new StringBuilder();
        for (int c = in.read(); c != '\n'; c = in.read()) {
            if (c < 0 || b.length() > 4096) throw new IOException("bad handshake");
            if (c != '\r') b.append((char) c);
        }
        return b.toString();
    }

    void send(String text) throws IOException { frame(0x1, text.getBytes(StandardCharsets.UTF_8)); }

    private synchronized void frame(int opcode, byte[] data) throws IOException {
        ByteArrayOutputStream f = new ByteArrayOutputStream();
        f.write(0x80 | opcode);
        if (data.length < 126) f.write(0x80 | data.length);
        else if (data.length < 65536) { f.write(0x80 | 126); f.write(data.length >> 8); f.write(data.length); }
        else throw new IOException("message too large");
        byte[] mask = new byte[4];
        random.nextBytes(mask);
        f.write(mask);
        for (int i = 0; i < data.length; i++) f.write(data[i] ^ mask[i & 3]);
        out.write(f.toByteArray());
        out.flush();
    }

    /** Next text message; answers pings itself; throws when the connection ends. */
    String receive() throws IOException {
        while (true) {
            int b0 = in.readUnsignedByte(), b1 = in.readUnsignedByte();
            if ((b0 & 0x80) == 0 || (b1 & 0x80) != 0) throw new IOException("unsupported frame");
            long n = b1 & 0x7f;
            if (n == 126) n = in.readUnsignedShort();
            else if (n == 127) n = in.readLong();
            if (n < 0 || n > MAX_MESSAGE) throw new IOException("message too large");
            byte[] data = new byte[(int) n];
            in.readFully(data);
            switch (b0 & 0x0f) {
                case 0x1: return new String(data, StandardCharsets.UTF_8);
                case 0x9: frame(0xA, data); break;
                case 0xA: break;
                default: throw new IOException("connection closed");
            }
        }
    }

    /**
     * Safe on any thread: closing TLS writes to the network, which Android forbids on
     * the main thread (it crashed onDestroy, 0.5.0).
     */
    @Override public void close() {
        new Thread(() -> { try { socket.close(); } catch (IOException ignored) { } }, "ws-close").start();
    }
}
