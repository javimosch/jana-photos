package fr.intrane.mediabackup;

import android.content.Context;
import android.graphics.Bitmap;
import android.graphics.BitmapFactory;
import android.os.Handler;
import android.os.Looper;
import android.util.LruCache;
import android.widget.ImageView;
import java.io.IOException;
import java.util.concurrent.LinkedBlockingDeque;
import java.util.concurrent.ThreadPoolExecutor;
import java.util.concurrent.TimeUnit;

/** Server pictures for the grid, newest request first, kept in memory only. */
final class CloudThumbs {
    // a stack: what was scrolled to last is on screen, so it goes first
    private static final LinkedBlockingDeque<Runnable> waiting = new LinkedBlockingDeque<Runnable>() {
        @Override public boolean offer(Runnable r) { return offerFirst(r); }
    };
    private static final ThreadPoolExecutor workers = new ThreadPoolExecutor(4, 4, 10, TimeUnit.SECONDS, waiting);
    private static final Handler main = new Handler(Looper.getMainLooper());
    private static final LruCache<String, Bitmap> cache =
            new LruCache<String, Bitmap>((int) (Runtime.getRuntime().maxMemory() / 8)) {
                @Override protected int sizeOf(String k, Bitmap b) { return b.getByteCount(); }
            };

    static void load(Context c, ImageView into, String sha, int pixels) {
        String key = "cloud|" + sha;
        if (key.equals(into.getTag())) return;
        into.setTag(key);
        Bitmap have = cache.get(key);
        into.setImageBitmap(have);
        if (have != null) return;
        Context app = c.getApplicationContext();
        workers.execute(() -> {
            if (!key.equals(into.getTag())) return; // scrolled away: not worth fetching
            try {
                byte[] data = CloudClient.get(app, "/v1/cloud/thumb/" + sha, -1, 0, 4 << 20);
                BitmapFactory.Options o = new BitmapFactory.Options();
                o.inJustDecodeBounds = true;
                BitmapFactory.decodeByteArray(data, 0, data.length, o);
                o.inSampleSize = Math.max(1, Math.min(o.outWidth, o.outHeight) / pixels);
                o.inJustDecodeBounds = false;
                Bitmap b = BitmapFactory.decodeByteArray(data, 0, data.length, o);
                if (b == null) return;
                cache.put(key, b);
                main.post(() -> { if (key.equals(into.getTag())) into.setImageBitmap(b); });
            } catch (IOException | RuntimeException | OutOfMemoryError e) {
                main.post(() -> { if (key.equals(into.getTag())) into.setTag(null); }); // tried again when shown again
            }
        });
    }
}
