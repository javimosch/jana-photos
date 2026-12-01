package fr.intrane.mediabackup;

import java.io.File;
import java.net.URL;

/** Sends one file the way the app does, one attempt. Used by interrupt_test.py. */
public class TransferDriver {
    public static void main(String[] a) throws Exception {
        // server token pin file sha size mtime delayMillisPerChunk
        Transfer.Source source = new Transfer.Source(new File(a[3]), a[4], Long.parseLong(a[5]), Long.parseLong(a[6]),
                "alice-camera", "2026-11");
        long delay = Long.parseLong(a[7]);
        try {
            System.out.println(new Transfer(new URL(a[0]), a[1], a[2]).send(source, new Transfer.Control() {
                public String stopReason() { return null; }
                private boolean started;
                @Override public void at(long offset) {
                    if (!started) System.out.println("start " + offset);
                    started = true;
                }
                public void sent(int n) {
                    System.out.println("sent " + n);
                    try { Thread.sleep(delay); } catch (InterruptedException ignored) { }
                }
            }));
        } catch (Transfer.Refused e) { System.out.println("REFUSED " + e.getMessage()); }
        catch (java.io.IOException e) { System.out.println("RETRY " + e.getMessage()); }
    }
}
