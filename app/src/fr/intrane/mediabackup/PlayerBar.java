package fr.intrane.mediabackup;

import android.app.Activity;
import android.content.res.ColorStateList;
import android.os.Handler;
import android.os.Looper;
import android.os.SystemClock;
import android.view.Gravity;
import android.view.View;
import android.widget.*;

/**
 * Play, pause and a position slider as part of the viewer's own layout. Android's
 * floating MediaController opens in the activity's window, behind a full-screen
 * dialog, so it was never seen.
 */
final class PlayerBar extends LinearLayout {
    private final Handler handler = new Handler(Looper.getMainLooper());
    private final Playback state = new Playback();
    private final Button play;
    private final SeekBar slider;
    private final TextView time, note;
    private MediaController.MediaPlayerControl player; // null until the video is ready
    private boolean dragging;
    private final Runnable tick = new Runnable() {
        @Override public void run() {
            refresh();
            handler.postDelayed(this, 300);
        }
    };

    PlayerBar(Activity activity) {
        super(activity);
        setOrientation(VERTICAL);
        float dp = activity.getResources().getDisplayMetrics().density;
        note = new TextView(activity);
        note.setTextColor(HomeActivity.DIM);
        note.setTextSize(12);
        note.setGravity(Gravity.CENTER);
        addView(note);
        LinearLayout line = new LinearLayout(activity);
        line.setGravity(Gravity.CENTER_VERTICAL);
        play = new Button(activity);
        play.setTextSize(16);
        play.setTextColor(HomeActivity.INK);
        play.setBackgroundColor(0);
        play.setOnClickListener(v -> toggle());
        line.addView(play, new LayoutParams((int) (56 * dp), (int) (48 * dp)));
        slider = new SeekBar(activity);
        slider.setProgressTintList(ColorStateList.valueOf(HomeActivity.ACCENT));
        slider.setThumbTintList(ColorStateList.valueOf(HomeActivity.ACCENT));
        slider.setContentDescription("Position in the video");
        slider.setOnSeekBarChangeListener(new SeekBar.OnSeekBarChangeListener() {
            @Override public void onProgressChanged(SeekBar s, int at, boolean byUser) {
                if (byUser && player != null) time.setText(Playback.clock(at) + " / " + Playback.clock(player.getDuration()));
            }
            @Override public void onStartTrackingTouch(SeekBar s) { dragging = true; }
            @Override public void onStopTrackingTouch(SeekBar s) {
                dragging = false;
                if (player != null) player.seekTo(s.getProgress()); // once, on release: each jump fetches
                refresh();
            }
        });
        line.addView(slider, new LayoutParams(0, -2, 1));
        time = new TextView(activity);
        time.setTextColor(HomeActivity.INK);
        time.setTextSize(13);
        line.addView(time);
        addView(line);
        setVisibility(View.INVISIBLE);
    }

    void attach(MediaController.MediaPlayerControl ready) {
        player = ready;
        setVisibility(View.VISIBLE);
        handler.removeCallbacks(tick);
        handler.post(tick);
    }

    /** Call before the player is released. */
    void detach() {
        handler.removeCallbacks(tick);
        player = null;
    }

    void toggle() {
        if (player == null) return;
        if (player.isPlaying()) player.pause(); else player.start();
        refresh();
    }

    private void refresh() {
        if (player == null) return;
        boolean playing = player.isPlaying();
        int length = Math.max(0, player.getDuration()), at = player.getCurrentPosition();
        play.setText(playing ? "❚❚" : "▶");
        play.setContentDescription(playing ? "Pause" : "Play");
        note.setText(state.waiting(playing, at, SystemClock.elapsedRealtime()) ? "Waiting for the video…" : "");
        if (dragging) return;
        slider.setMax(length);
        slider.setProgress(at);
        time.setText(Playback.clock(at) + " / " + Playback.clock(length));
    }
}
