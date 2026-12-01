package fr.intrane.mediabackup;

import java.io.IOException;
import java.security.GeneralSecurityException;
import java.security.MessageDigest;
import java.security.cert.CertificateException;
import java.security.cert.X509Certificate;
import javax.net.ssl.SSLContext;
import javax.net.ssl.SSLSocketFactory;
import javax.net.ssl.TrustManager;
import javax.net.ssl.X509TrustManager;

final class Tls {
    /** Trusts exactly one certificate, whatever address it is reached at. */
    static SSLSocketFactory pinned(String pin) throws IOException {
        X509TrustManager only = new X509TrustManager() {
            @Override public void checkServerTrusted(X509Certificate[] chain, String type) throws CertificateException {
                try {
                    StringBuilder hex = new StringBuilder();
                    for (byte b : MessageDigest.getInstance("SHA-256").digest(chain[0].getEncoded()))
                        hex.append(String.format("%02x", b & 0xff));
                    if (!hex.toString().equals(pin)) throw new CertificateException("certificate fingerprint does not match");
                } catch (java.security.NoSuchAlgorithmException e) { throw new CertificateException(e); }
            }
            @Override public void checkClientTrusted(X509Certificate[] chain, String type) throws CertificateException {
                throw new CertificateException("not a server");
            }
            @Override public X509Certificate[] getAcceptedIssuers() { return new X509Certificate[0]; }
        };
        try {
            SSLContext context = SSLContext.getInstance("TLS");
            context.init(null, new TrustManager[]{only}, null);
            return context.getSocketFactory();
        } catch (GeneralSecurityException e) { throw new IOException(e); }
    }
}
