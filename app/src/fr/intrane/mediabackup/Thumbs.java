package fr.intrane.mediabackup;

import android.graphics.Bitmap;
import android.graphics.BitmapFactory;
import android.graphics.ImageDecoder;
import android.media.ThumbnailUtils;
import android.os.Build;
import android.os.Handler;
import android.os.Looper;
import android.provider.MediaStore;
import android.util.LruCache;
import android.util.Size;
import android.widget.ImageView;
import java.io.File;
import java.io.IOException;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;

/** Small pictures for the grids, made off the main thread and kept in memory only. Files are only read. */
final class Thumbs {
    private static final ExecutorService workers = Executors.newFixedThreadPool(3);
    private static final Handler main = new Handler(Looper.getMainLooper());
    private static final LruCache<String, Bitmap> cache =
            new LruCache<String, Bitmap>((int) (Runtime.getRuntime().maxMemory() / 8)) {
                @Override protected int sizeOf(String k, Bitmap b) { return b.getByteCount(); }
            };

    static void load(ImageView into, Cleanup.Photo p, int pixels) {
        String key = p.path + '|' + p.size + '|' + p.mtime + '|' + pixels;
        if (key.equals(into.getTag())) return;
        into.setTag(key); // a recycled view must not receive an earlier picture
        Bitmap have = cache.get(key);
        into.setImageBitmap(have);
        if (have != null) return;
        workers.execute(() -> {
            if (!key.equals(into.getTag())) return; // scrolled away meanwhile
            Bitmap b = decode(new File(p.path), p.video(), pixels);
            if (b == null) return;
            cache.put(key, b);
            main.post(() -> { if (key.equals(into.getTag())) into.setImageBitmap(b); });
        });
    }

    /** Null when the file cannot be shown. */
    static Bitmap decode(File file, boolean video, int pixels) {
        try {
            if (Build.VERSION.SDK_INT >= 29) {
                Size size = new Size(pixels, pixels);
                return video ? ThumbnailUtils.createVideoThumbnail(file, size, null) : ThumbnailUtils.createImageThumbnail(file, size, null);
            }
            if (video) return ThumbnailUtils.createVideoThumbnail(file.getPath(), MediaStore.Images.Thumbnails.MINI_KIND);
            if (Build.VERSION.SDK_INT >= 28)
                return ImageDecoder.decodeBitmap(ImageDecoder.createSource(file), (d, info, src) -> {
                    int longest = Math.max(info.getSize().getWidth(), info.getSize().getHeight());
                    d.setTargetSampleSize(Math.max(1, longest / pixels));
                });
            BitmapFactory.Options o = new BitmapFactory.Options();
            o.inJustDecodeBounds = true;
            BitmapFactory.decodeFile(file.getPath(), o);
            o.inSampleSize = Math.max(1, Math.max(o.outWidth, o.outHeight) / pixels);
            o.inJustDecodeBounds = false;
            return BitmapFactory.decodeFile(file.getPath(), o);
        } catch (IOException | RuntimeException | OutOfMemoryError e) {
            return null; // damaged or unsupported: the cell stays blank, its badge still shows
        }
    }
}
