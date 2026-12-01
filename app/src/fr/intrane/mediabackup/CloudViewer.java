package fr.intrane.mediabackup;

import android.app.Dialog;
import android.graphics.Bitmap;
import android.graphics.BitmapFactory;
import android.graphics.ImageDecoder;
import android.media.MediaDataSource;
import android.media.MediaPlayer;
import android.os.Build;
import android.view.Gravity;
import android.view.SurfaceHolder;
import android.view.SurfaceView;
import android.view.View;
import android.widget.*;
import java.io.IOException;
import java.nio.ByteBuffer;
import java.util.Collections;

/** One backed-up photo or video, fetched to memory while it is looked at. A video is loaded a little ahead. */
final class CloudViewer {
    private static final int LARGEST_PHOTO = 60 << 20, SHOWN_PIXELS = 2048;
    private final HomeActivity home;
    private final Cloud.Item item;
    private volatile boolean closed;
    private MediaPlayer player;
    private TextView wait;
    private PlayerBar bar; // videos only
    private Cloud.Blocks blocks;

    CloudViewer(HomeActivity home, Cloud.Item item) {
        this.home = home;
        this.item = item;
    }

    /** action: what the main button does ("Move to Trash" or "Restore"), or null label for none. It gets the dialog to close. */
    void show(String about, Cleanup.Photo onPhone, String label, java.util.function.Consumer<Dialog> action) {
        Dialog d = new Dialog(home, android.R.style.Theme_DeviceDefault_NoActionBar);
        LinearLayout c = home.column();
        c.setBackgroundColor(HomeActivity.BG);
        int pad = home.dp(12);
        c.setPadding(pad, pad, pad, pad);
        c.setFitsSystemWindows(true);
        c.addView(home.text(item.name + "  ·  " + home.size(item.size), 14, HomeActivity.INK));
        FrameLayout frame = new FrameLayout(home);
        c.addView(frame, new LinearLayout.LayoutParams(-1, 0, 1));
        wait = home.text(item.video ? "Opening the video…" : "Loading the photo…", 14, HomeActivity.DIM);
        wait.setGravity(Gravity.CENTER);
        if (item.video) video(frame); else photo(frame);
        frame.addView(wait, new FrameLayout.LayoutParams(-1, -2, Gravity.CENTER));
        if (item.video) c.addView(bar = new PlayerBar(home));
        c.addView(home.note(about + (onPhone == null ? "" : "\nAlso on this phone."), false));
        if (onPhone != null) c.addView(home.actions(home.pill("Check backup health", false,
                v -> new CheckDialog(home, onPhone, home.reportedDisks(), home.noVideoDisks()).show())));
        android.widget.Button close = home.pill("Close", false, v -> d.dismiss());
        c.addView(label == null ? home.actions(close) : home.actions(close, home.pill(label, true, v -> action.accept(d))));
        d.setContentView(c);
        d.setOnDismissListener(x -> {
            closed = true;
            if (bar != null) bar.detach();
            if (blocks != null) blocks.close(); // first: a player waiting for a part must not hold up release()
            if (player != null) player.release();
            player = null;
        });
        d.show();
    }

    private void photo(FrameLayout frame) {
        ImageView image = new ImageView(home);
        image.setScaleType(ImageView.ScaleType.FIT_CENTER);
        frame.addView(image, new FrameLayout.LayoutParams(-1, -1));
        if (item.size > LARGEST_PHOTO) {
            wait.setText("This picture is too large to show here.");
            return;
        }
        new Thread(() -> {
            Bitmap b = null;
            String why = "This picture can’t be shown here.";
            try {
                byte[] data = CloudClient.get(home, "/v1/cloud/file/" + item.sha, -1, 0, LARGEST_PHOTO);
                b = decode(data);
            } catch (IOException e) {
                why = e instanceof CloudClient.Refused ? e.getMessage() : "No connection to the server.";
            } catch (RuntimeException | OutOfMemoryError e) { /* shown below */ }
            Bitmap got = b;
            String problem = why;
            home.runOnUiThread(() -> {
                if (closed) return;
                if (got == null) wait.setText(problem);
                else { image.setImageBitmap(got); wait.setVisibility(View.GONE); }
            });
        }, "cloud-photo").start();
    }

    private static Bitmap decode(byte[] data) throws IOException {
        if (Build.VERSION.SDK_INT >= 28) // also turns the picture the way the camera recorded
            return ImageDecoder.decodeBitmap(ImageDecoder.createSource(ByteBuffer.wrap(data)), (d, info, src) ->
                    d.setTargetSampleSize(Math.max(1, Math.max(info.getSize().getWidth(), info.getSize().getHeight()) / SHOWN_PIXELS)));
        BitmapFactory.Options o = new BitmapFactory.Options();
        o.inJustDecodeBounds = true;
        BitmapFactory.decodeByteArray(data, 0, data.length, o);
        o.inSampleSize = Math.max(1, Math.max(o.outWidth, o.outHeight) / SHOWN_PIXELS);
        o.inJustDecodeBounds = false;
        return BitmapFactory.decodeByteArray(data, 0, data.length, o);
    }

    /** Plays while fetching: the player asks for the parts it needs. */
    private void video(FrameLayout frame) {
        SurfaceView surface = new SurfaceView(home);
        frame.addView(surface, new FrameLayout.LayoutParams(-1, -1, Gravity.CENTER));
        blocks = new Cloud.Blocks((from, length) -> {
            if (closed) throw new IOException("closed");
            return CloudClient.get(home.getApplicationContext(), "/v1/cloud/file/" + item.sha, from, length, length);
        }, item.size);
        surface.getHolder().addCallback(new SurfaceHolder.Callback() {
            @Override public void surfaceCreated(SurfaceHolder holder) {
                if (player != null) { player.setDisplay(holder); return; }
                if (closed) return;
                player = new MediaPlayer();
                MediaPlayer p = player;
                p.setDisplay(holder);
                p.setOnErrorListener((m, a, b) -> {
                    bar.detach();
                    wait.setVisibility(View.VISIBLE);
                    wait.setText("This video can’t be played right now.");
                    return true;
                });
                p.setOnVideoSizeChangedListener((m, w, h) -> {
                    if (w <= 0 || h <= 0 || frame.getWidth() == 0) return;
                    float scale = Math.min(frame.getWidth() / (float) w, frame.getHeight() / (float) h);
                    surface.setLayoutParams(new FrameLayout.LayoutParams((int) (w * scale), (int) (h * scale), Gravity.CENTER));
                });
                p.setOnPreparedListener(m -> {
                    if (closed) return;
                    wait.setVisibility(View.GONE);
                    p.start();
                    frame.setOnClickListener(v -> bar.toggle());
                    bar.attach(controls(p));
                });
                p.setDataSource(new MediaDataSource() {
                    @Override public int readAt(long position, byte[] into, int offset, int length) throws IOException {
                        return length == 0 ? 0 : blocks.read(position, into, offset, length);
                    }
                    @Override public long getSize() { return item.size; }
                    @Override public void close() { }
                });
                p.prepareAsync();
            }
            @Override public void surfaceChanged(SurfaceHolder holder, int format, int w, int h) { }
            @Override public void surfaceDestroyed(SurfaceHolder holder) {
                if (player != null) player.setDisplay(null);
            }
        });
    }

    private MediaController.MediaPlayerControl controls(MediaPlayer p) {
        return new MediaController.MediaPlayerControl() {
            private boolean gone() { return p != player; }
            @Override public void start() { if (!gone()) p.start(); }
            @Override public void pause() { if (!gone()) p.pause(); }
            @Override public int getDuration() { return gone() ? 0 : p.getDuration(); }
            @Override public int getCurrentPosition() { return gone() ? 0 : p.getCurrentPosition(); }
            @Override public void seekTo(int ms) { if (!gone()) p.seekTo(ms); }
            @Override public boolean isPlaying() { return !gone() && p.isPlaying(); }
            @Override public int getBufferPercentage() { return 0; }
            @Override public boolean canPause() { return true; }
            @Override public boolean canSeekBackward() { return true; }
            @Override public boolean canSeekForward() { return true; }
            @Override public int getAudioSessionId() { return gone() ? 0 : p.getAudioSessionId(); }
        };
    }
}
