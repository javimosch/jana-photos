package fr.intrane.mediabackup;

import android.app.Activity;
import android.app.AlertDialog;
import android.app.Dialog;
import android.content.Context;
import android.content.Intent;
import android.graphics.Color;
import android.graphics.Typeface;
import android.graphics.drawable.GradientDrawable;
import android.os.Bundle;
import android.os.Handler;
import android.os.Looper;
import android.view.Gravity;
import android.view.View;
import android.view.ViewGroup;
import android.widget.*;
import java.util.*;

/**
 * The basic view: Gallery, Cleanup, Backup, Settings. MainActivity is the technical
 * view. Cleanup is a PREVIEW: no code reachable from here deletes or changes a file.
 */
public class HomeActivity extends Activity {
    static final int BG = 0xff101512, CARD = 0xff1a221e, INK = 0xffe8eee9, DIM = 0xff9aa8a0,
            ACCENT = 0xff5cc69a, ON_ACCENT = 0xff06251a, SOFT = 0xff1e3a2e, WARN = 0xfff0c267, WARN_SOFT = 0xff3a2f14,
            YES = 0xff17784f, ONE = 0xff2f6690, NO = 0xff5d6560, HEART = 0xffc2305a, LINE = 0xff34423b;
    private static final int GALLERY = 0, CLEANUP = 1, BACKUPS = 2, SETTINGS = 3, COLUMNS = 3;
    private static final String[] TABS = {"Gallery", "Cleanup", "Backups", "Settings"};
    private static final String[] FILTERS = {"All", "Not backed up", "♥ Favorites"};

    private final Handler handler = new Handler(Looper.getMainLooper());
    private final Runnable tick = new Runnable() {
        @Override public void run() { render(); handler.postDelayed(this, 1000); }
    };
    private final Map<String, String> cleaned = new HashMap<>(); // month to what its cleanup did
    private List<android.net.Uri> trashedUris = new ArrayList<>();
    private String trashing, trashed; // month and summary waiting for Android's answer
    private static final String[] ICONS = {"▦", "✦", "⇪", "⚙"};
    private final LinearLayout[] nav = new LinearLayout[TABS.length];
    private TextView title;
    private Button back;
    private FrameLayout body;
    private int tab = GALLERY, filter;
    private Cleanup.Kind kind = Cleanup.Kind.ALL;
    private boolean bySize;
    private String review; // the month being examined, or null
    private String screen = "", shown = "";
    private Grid grid;
    private CloudTab cloud; // kept while the screen lives, so that going back does not reload
    private static final long UNDO_SHOWN = 30 * 1000L;
    private final FavoriteLog.Undo undo = new FavoriteLog.Undo();
    private LinearLayout undoBar;
    private TextView undoText;
    private final Runnable hideUndo = () -> { undo.take(); undoBar.setVisibility(View.GONE); };
    private LinearLayout above, below;
    private ScrollView scroll;

    @Override protected void onCreate(Bundle saved) {
        super.onCreate(saved);
        Cleanup.useGalleryDisk(Config.prefs(this).getString("galleryDisk", ""));
        if (saved != null) {
            tab = saved.getInt("tab"); filter = saved.getInt("filter"); review = saved.getString("review");
            kind = Cleanup.Kind.values()[saved.getInt("kind")]; bySize = saved.getBoolean("bySize");
        }
        if ("backup".equals(getIntent().getStringExtra("tab"))) tab = SETTINGS; // backup status lives there
        LinearLayout root = column();
        root.setBackgroundColor(BG);
        root.setFitsSystemWindows(true);
        // the screens are dark already: MIUI's forced dark mode was recolouring the buttons
        if (android.os.Build.VERSION.SDK_INT >= 29) getWindow().getDecorView().setForceDarkAllowed(false);
        LinearLayout top = row();
        top.setPadding(dp(8), dp(6), dp(12), dp(6));
        top.setGravity(Gravity.CENTER_VERTICAL);
        top.setMinimumHeight(dp(56));
        back = pill("‹", false, v -> goBack());
        back.setContentDescription("Back");
        back.setTextSize(26);
        back.setBackgroundColor(Color.TRANSPARENT);
        back.setLayoutParams(new LinearLayout.LayoutParams(dp(44), dp(44)));
        back.setPadding(0, 0, 0, dp(4));
        top.addView(back);
        title = text("", 21, INK);
        title.setTypeface(Typeface.DEFAULT_BOLD);
        title.setPadding(dp(8), 0, 0, 0);
        top.addView(title, weight());
        root.addView(top);
        body = new FrameLayout(this);
        root.addView(body, new LinearLayout.LayoutParams(-1, 0, 1));
        undoBar = row();
        undoBar.setBackgroundColor(SOFT);
        undoBar.setGravity(Gravity.CENTER_VERTICAL);
        undoBar.setPadding(dp(16), dp(2), dp(10), dp(2));
        undoText = text("", 14, INK);
        undoBar.addView(undoText, weight());
        undoBar.addView(pill("Undo", true, v -> {
            handler.removeCallbacks(hideUndo);
            Favorites.set(this, undo.take(), true, FavoriteLog.Where.UNDO);
            undoBar.setVisibility(View.GONE);
            render();
        }));
        undoBar.setVisibility(View.GONE);
        root.addView(undoBar);
        LinearLayout bottom = row();
        bottom.setBackgroundColor(CARD);
        bottom.setPadding(0, dp(8), 0, dp(8));
        for (int i = 0; i < TABS.length; i++) {
            final int to = i;
            LinearLayout item = column();
            item.setGravity(Gravity.CENTER_HORIZONTAL);
            TextView icon = text(ICONS[i], 17, INK);
            icon.setGravity(Gravity.CENTER);
            item.addView(icon, new LinearLayout.LayoutParams(dp(56), dp(30)));
            TextView name = text(TABS[i], 12, DIM);
            name.setGravity(Gravity.CENTER);
            item.addView(name);
            item.setContentDescription(TABS[i]);
            item.setFocusable(true);
            item.setOnClickListener(v -> { tab = to; review = null; render(); });
            nav[i] = item;
            bottom.addView(item, weight());
        }
        root.addView(bottom);
        setContentView(root);
    }

    @Override protected void onSaveInstanceState(Bundle out) {
        super.onSaveInstanceState(out);
        out.putInt("tab", tab);
        out.putInt("filter", filter);
        out.putString("review", review);
        out.putInt("kind", kind.ordinal());
        out.putBoolean("bySize", bySize);
    }

    @Override protected void onResume() {
        super.onResume();
        if (Config.enabled(this)) { // the system may have removed the service; opening the app brings it back
            BackupService.scheduleWatchdog(this);
            BackupService.start(this, BackupService.OPENED);
        }
        shown = "";
        handler.post(tick);
    }

    @Override protected void onPause() { handler.removeCallbacks(tick); super.onPause(); }

    @Override public void onBackPressed() {
        if (tab == BACKUPS && cloud != null && cloud.back()) return;
        if (review != null || tab != GALLERY) goBack();
        else super.onBackPressed();
    }

    private void goBack() {
        if (review != null) review = null;
        else tab = GALLERY;
        render();
    }

    private void redraw() { shown = ""; render(); }

    // ---- what the screens are built from

    /** The last finished check of the current folders, or null: cleanup trusts nothing less. */
    private Inventory.Report finished() {
        Inventory.Report r = Inventory.lastDone;
        return r != null && r.revision == Folders.revision(this) ? r : null;
    }

    private Inventory.Report viewed() {
        Inventory.Report r = finished();
        return r != null ? r : Inventory.report;
    }

    private static long fingerprint(Inventory.Report r) {
        long h = r.photos.size();
        for (Cleanup.Photo p : r.photos) h = h * 31 + p.path.hashCode() * 7L + p.why.ordinal() + p.size + p.mtime;
        return h;
    }

    private void render() {
        Inventory.Report r = viewed();
        String now = review != null ? "review:" + review : TABS[tab];
        StringBuilder key = new StringBuilder(now).append('|').append(filter).append(kind).append(bySize).append('|').append(fingerprint(r))
                .append('|').append(Favorites.revision()).append('|').append(finished() != null).append('|').append(cleaned)
                .append('|').append(Config.enabled(this)).append(Config.canReadFiles(this)).append(onlyOld()).append(r.replicas);
        if (tab == SETTINGS) key.append(Inventory.nextCheckAt).append(Inventory.slow).append(State.connection).append(Config.uploads(this)).append(Config.useMobile(this))
                .append(Config.selectionRevision(this)).append(Inventory.report.phase).append(Inventory.report.uploaded)
                .append(Inventory.report.toUpload).append(Inventory.report.uploadNote);
        if (tab == SETTINGS) key.append(State.connection);
        if (tab == BACKUPS) key = new StringBuilder(now).append(Config.enabled(this)).append(Config.token(this).isEmpty());
        if (tab == CLEANUP) key.append(r.at / 60000);
        if (key.toString().equals(shown)) return;
        shown = key.toString();
        for (int i = 0; i < nav.length; i++) {
            nav[i].setSelected(i == tab);
            nav[i].getChildAt(0).setBackground(i == tab ? rounded(SOFT, 15) : null);
            TextView name = (TextView) nav[i].getChildAt(1);
            name.setTextColor(i == tab ? INK : DIM);
            name.setTypeface(i == tab ? Typeface.DEFAULT_BOLD : Typeface.DEFAULT);
        }
        back.setVisibility(review != null ? View.VISIBLE : View.GONE);
        boolean fresh = !now.equals(screen);
        screen = now;
        if (fresh) {
            body.removeAllViews();
            above = column();
            below = column();
            if (review == null && tab == BACKUPS && !Config.token(this).isEmpty()) {
                scroll = null;
                grid = null;
                if (cloud == null) cloud = new CloudTab(this);
                body.addView(cloud.view());
                cloud.shown();
            } else if (review != null || tab == GALLERY) {
                scroll = null;
                grid = new Grid(this);
                LinearLayout all = column();
                all.addView(above);
                all.addView(grid.list, new LinearLayout.LayoutParams(-1, 0, 1));
                all.addView(below);
                body.addView(all);
            } else {
                grid = null;
                scroll = new ScrollView(this);
                scroll.addView(above);
                body.addView(scroll);
            }
        }
        if (review == null && tab == BACKUPS && !Config.token(this).isEmpty()) { // the tab draws itself
            title.setText("Backups");
            return;
        }
        int at = scroll == null ? 0 : scroll.getScrollY();
        above.removeAllViews();
        below.removeAllViews();
        above.setPadding(dp(10), 0, dp(10), grid == null ? dp(16) : 0);
        if (review != null) showReview(r);
        else if (tab == GALLERY) showGallery(r);
        else if (tab == CLEANUP) showCleanup();
        else if (tab == BACKUPS) { title.setText("Backups"); needsSetup(); }
        else showSettings(r);
        if (!fresh && scroll != null) scroll.post(() -> scroll.scrollTo(0, at));
    }

    private boolean needsSetup() {
        if (Config.enabled(this) && Config.canReadFiles(this)) return false;
        LinearLayout c = card(above);
        c.addView(text(!Config.enabled(this) ? "Backup is off" : "The app cannot read your photos yet", 17, INK));
        c.addView(text(Config.token(this).isEmpty() ? "On the gallery page choose “Set up a phone”, then scan the code with this phone's camera. "
                + "Setting up by hand is in the technical view." : "Open the technical view to finish.", 14, DIM));
        c.addView(pill("Open technical view", true, v -> technical()));
        return true;
    }

    // ---- Gallery

    private void showGallery(Inventory.Report r) {
        title.setText("Photos");
        needsSetup();
        LinearLayout chips = row();
        chips.setPadding(0, 0, 0, dp(6));
        for (int i = 0; i < FILTERS.length; i++) {
            final int to = i;
            Button b = pill(FILTERS[i], filter == i, v -> { filter = to; render(); });
            b.setTextSize(13);
            LinearLayout.LayoutParams chip = new LinearLayout.LayoutParams(-2, dp(34));
            chip.setMarginEnd(dp(8));
            chips.addView(b, chip);
        }
        above.addView(chips);
        LinearLayout more = row();
        more.setPadding(0, 0, 0, dp(4));
        String[] kinds = {"All types", "Photos", "Videos"};
        for (Cleanup.Kind k : Cleanup.Kind.values())
            chip(more, kinds[k.ordinal()], kind == k, v -> { kind = k; restart(); });
        chip(more, bySize ? "↓ Largest" : "↓ Newest", bySize, v -> { bySize = !bySize; restart(); });
        chip(more, "🗑 Phone Trash", false, v -> startActivity(new Intent(this, PhoneTrashActivity.class)));
        HorizontalScrollView sideways = new HorizontalScrollView(this);
        sideways.setHorizontalScrollBarEnabled(false);
        sideways.addView(more);
        above.addView(sideways);
        if (finished() == null) above.addView(note("Checking your photos… " + r.hashed + "/" + r.total
                + ". Badges appear as the server answers.", false));
        Set<String> favorites = Favorites.all(this);
        TreeMap<String, List<Cleanup.Photo>> months = new TreeMap<>(Collections.reverseOrder());
        TreeMap<String, Integer> missing = new TreeMap<>();
        TreeMap<String, Integer> once = new TreeMap<>();
        for (Cleanup.Photo p : r.photos) {
            if (!p.backedUp()) missing.merge(p.month, 1, Integer::sum);
            if (Cleanup.savedOnce(p.why)) once.merge(p.month, 1, Integer::sum);
        }
        List<Cleanup.Photo> shownPhotos = new ArrayList<>();
        long total = 0;
        for (Cleanup.Photo p : Cleanup.view(r.photos, kind, bySize)) {
            if (filter == 1 && p.backedUp() || filter == 2 && !p.favorite(favorites)) continue;
            shownPhotos.add(p);
            total += p.size;
            months.computeIfAbsent(p.month, k -> new ArrayList<>()).add(p);
        }
        List<Object> rows = new ArrayList<>();
        if (bySize) { // one list across all months, to find what takes the most room
            if (!shownPhotos.isEmpty()) {
                rows.add("Largest first   ·   " + Cleanup.files(shownPhotos.size()) + ", " + size(total));
                chunk(rows, shownPhotos);
            }
            months.clear();
        }
        for (Map.Entry<String, List<Cleanup.Photo>> m : months.entrySet()) {
            int no = missing.containsKey(m.getKey()) ? missing.get(m.getKey()) : 0;
            rows.add(monthName(m.getKey()) + "   ·   " + Cleanup.monthNote(no, once.getOrDefault(m.getKey(), 0)));
            chunk(rows, m.getValue());
        }
        if (rows.isEmpty()) rows.add("Nothing here yet.");
        grid.sizes = bySize;
        grid.show(rows, favorites, false);
    }

    void chip(LinearLayout into, String label, boolean on, View.OnClickListener tap) {
        Button b = pill(label, on, tap);
        b.setTextSize(13);
        LinearLayout.LayoutParams at = new LinearLayout.LayoutParams(-2, dp(34));
        at.setMarginEnd(dp(8));
        into.addView(b, at);
    }

    /** A new choice of what to list starts at the top. */
    private void restart() {
        render();
        if (grid != null) grid.list.setSelection(0);
    }

    private static void chunk(List<Object> rows, List<Cleanup.Photo> photos) {
        for (int i = 0; i < photos.size(); i += COLUMNS)
            rows.add(new ArrayList<>(photos.subList(i, Math.min(photos.size(), i + COLUMNS))));
    }

    // ---- Cleanup

    private boolean onlyOld() { return Config.prefs(this).getBoolean("cleanupOnlyOld", true); }

    private void showCleanup() {
        title.setText("Cleanup");
        above.addView(note("Removed files go to the phone's Trash: Android keeps them about 30 days, and they can be restored.", false));
        if (needsSetup()) return;
        Inventory.Report r = finished();
        if (r == null) {
            above.addView(note("Checking your photos first. Suggestions appear when the check has finished.", true));
            return;
        }
        for (Inventory.FolderReport f : r.folders)
            if (!f.error.isEmpty()) above.addView(note(f.path + ": " + f.error + ". Some files may be missing here.", true));
        Set<String> favorites = Favorites.all(this);
        List<Cleanup.Month> offered = new ArrayList<>();
        long free = 0;
        for (Cleanup.Month m : Cleanup.months(r.photos, favorites))
            if (Cleanup.suggested(m, System.currentTimeMillis(), onlyOld())) { offered.add(m); free += m.removableBytes; }
        above.addView(heading("Up to " + size(free) + " can be freed"));
        above.addView(text("From the check of " + when(r.at / 1000), 12, DIM));
        if (offered.isEmpty()) above.addView(note("No month to suggest. A month is suggested when files in it have two copies"
                + (onlyOld() ? " and it ended more than 30 days ago." : " and it is over."), false));
        for (Cleanup.Month m : offered) {
            LinearLayout c = card(above);
            if (cleaned.containsKey(m.id)) {
                c.addView(heading(monthName(m.id)));
                c.addView(text(cleaned.get(m.id) + ".", 14, DIM));
                c.addView(pill("Review again", false, v -> { cleaned.remove(m.id); render(); }));
                continue;
            }
            c.addView(heading("Remove " + monthName(m.id) + " to free " + size(m.removableBytes) + "?"));
            c.addView(text(Cleanup.files(m.removable) + " with two copies" + secondRead(r, m.id)
                    + (m.kept > 0 ? "\nKeeping " + m.kept + " ♥" : "")
                    + (m.locked > 0 ? "\n" + m.locked + " not backed up will stay" : ""), 14, DIM));
            LinearLayout strip = row();
            int n = 0;
            for (Cleanup.Photo p : r.photos) {
                if (!p.month.equals(m.id) || !p.removable(favorites)) continue;
                ImageView v = new ImageView(this);
                v.setScaleType(ImageView.ScaleType.CENTER_CROP);
                v.setBackgroundColor(NO);
                LinearLayout.LayoutParams at = new LinearLayout.LayoutParams(0, dp(62), 1);
                at.setMargins(dp(1), dp(6), dp(1), dp(2));
                strip.addView(v, at);
                Thumbs.load(v, p, dp(90));
                if (++n == 5) break;
            }
            c.addView(strip);
            c.addView(actions(pill("Yes", false, v -> confirm(m.id)),
                    pill("Not now", false, v -> toast("Kept as a suggestion for later.")),
                    pill("Examine", true, v -> { review = m.id; render(); })));
        }
    }

    /** " (second disk read <date> or later)" for the removable files of a month. */
    private String secondRead(Inventory.Report r, String month) {
        long oldest = Long.MAX_VALUE;
        for (Cleanup.Photo p : r.photos)
            if (p.month.equals(month) && p.backedUp())
                oldest = Math.min(oldest, Collections.max(Cleanup.secondCopies(p.copies).values()));
        return oldest == Long.MAX_VALUE ? "" : "\nSecond disk read " + when(oldest) + " or later";
    }

    private Cleanup.Month month(Inventory.Report r, String id) {
        for (Cleanup.Month m : Cleanup.months(r.photos, Favorites.all(this))) if (m.id.equals(id)) return m;
        return new Cleanup.Month(id);
    }

    private void showReview(Inventory.Report r) {
        title.setText(monthName(review));
        if (finished() == null) {
            above.addView(note("Waiting for a finished check.", true));
            grid.show(new ArrayList<>(), new HashSet<>(), true);
            return;
        }
        above.addView(note("Tap the photos you want to KEEP on this phone ♥. The others with ✓ go to the phone's Trash. "
                + "Hold a photo to view it.", false));
        Set<String> favorites = Favorites.all(this);
        List<Cleanup.Photo> photos = new ArrayList<>();
        List<String> shas = new ArrayList<>();
        for (Cleanup.Photo p : r.photos)
            if (p.month.equals(review)) { photos.add(p); if (p.favorite(favorites)) shas.add(p.sha); }
        Cleanup.Month m = month(r, review);
        if (!shas.isEmpty()) above.addView(pill("Clear this month's favorites", false, v ->
                new AlertDialog.Builder(this).setTitle("Clear favorites (" + m.kept + ")?")
                        .setMessage("They would be suggested for removal again.")
                        .setPositiveButton("Clear", (x, w) -> { favorite(shas, false, FavoriteLog.Where.CLEAR_MONTH); render(); })
                        .setNegativeButton("Cancel", null).show()));
        List<Object> rows = new ArrayList<>();
        chunk(rows, photos);
        grid.show(rows, favorites, true);

        below.setBackgroundColor(CARD);
        below.setPadding(dp(14), dp(8), dp(14), dp(6));
        below.addView(heading("Keeping " + m.kept + " ♥ · removing " + m.removable));
        below.addView(text("Frees " + size(m.removableBytes) + (m.locked > 0 ? " · " + m.locked + " not backed up stay" : ""), 13, DIM));
        Button go = pill("Free up " + size(m.removableBytes), true, v -> confirm(m.id));
        go.setEnabled(m.removable > 0);
        go.setAlpha(m.removable > 0 ? 1f : 0.4f);
        below.addView(actions(pill("Back", false, v -> goBack()), go));
    }

    /** The second step before removal: then each file is read again, and Android asks once more. */
    private void confirm(String id) {
        Inventory.Report r = finished();
        if (r == null) { toast("Wait for the check to finish."); return; }
        if (!PhoneTrash.supported()) { toast("Removing needs Android 11 or later."); return; }
        Cleanup.Month m = month(r, id);
        String bytes = size(m.removableBytes);
        StringBuilder s = new StringBuilder("Will go to the phone's Trash: " + Cleanup.files(m.removable) + ", " + bytes
                + "\nWill stay: " + Cleanup.files(m.staying()) + " (favorites: " + m.kept + ", not backed up: " + m.locked + ")");
        if (m.kept == 0) s.append("\n\n⚠ You have not kept any favorites from this month.");
        if (m.uncertain > 0) s.append("\n\n⚠ ").append(m.uncertain)
                .append(" of them have an uncertain date and may belong to another month.");
        s.append("\n\nEach file is read again first and goes only if it is unchanged. Backup copies are not touched.")
                .append(" Android keeps trashed files about 30 days; they can be restored from the Trash.");
        new AlertDialog.Builder(this).setTitle("Free up " + bytes + "?").setMessage(s)
                .setPositiveButton("Move to Trash", (x, w) -> trash(r, id))
                .setNegativeButton("Cancel", null).show();
    }

    private void trash(Inventory.Report r, String id) {
        Set<String> favorites = Favorites.all(this);
        List<Cleanup.Photo> chosen = new ArrayList<>();
        for (Cleanup.Photo p : r.photos) if (p.month.equals(id) && p.removable(favorites)) chosen.add(p);
        moveToTrash(id, chosen);
    }

    /** id: the cleanup month, or "" for photos chosen one by one in the viewer. */
    private void moveToTrash(String id, List<Cleanup.Photo> chosen) {
        toast("Checking " + Cleanup.files(chosen.size()) + " again…");
        new Thread(() -> {
            PhoneTrash.Plan plan = PhoneTrash.plan(this, chosen);
            runOnUiThread(() -> {
                String left = plan.leftAlone();
                if (plan.uris.isEmpty()) {
                    new AlertDialog.Builder(this).setTitle("Nothing to remove").setMessage("No file could be checked" + left + ". Run Check again, then try again.")
                            .setPositiveButton("OK", null).show();
                    return;
                }
                trashing = id;
                trashedUris = plan.uris;
                trashed = Cleanup.files(plan.uris.size()) + " (" + size(plan.bytes) + ") moved to the phone's Trash" + left;
                try { PhoneTrash.ask(this, plan); }
                catch (Exception e) { trashing = null; toast("Android refused: " + e.getMessage()); }
            });
        }, "cleanup-check").start();
    }

    @Override
    protected void onActivityResult(int request, int result, Intent data) {
        super.onActivityResult(request, result, data);
        if (request != PhoneTrash.REQUEST || trashing == null) return;
        if (result == Activity.RESULT_OK) {
            PhoneTrash.remember(this, trashedUris);
            if (!trashing.isEmpty()) cleaned.put(trashing, trashed);
            review = null;
            if (!trashing.isEmpty()) tab = CLEANUP;
            if (Config.enabled(this)) BackupService.start(this, BackupService.SCAN);
            new AlertDialog.Builder(this).setTitle("Done").setMessage(trashed + ".").setPositiveButton("OK", null).show();
        } else toast("Nothing was moved.");
        trashing = null;
        render();
    }

    /** Changes favorites. After a removal an Undo stays on screen for a while. */
    private void favorite(List<String> shas, boolean keep, FavoriteLog.Where where) {
        undo.after(keep, Favorites.set(this, shas, keep, where));
        handler.removeCallbacks(hideUndo);
        int n = undo.count();
        undoBar.setVisibility(n > 0 ? View.VISIBLE : View.GONE);
        if (n == 0) return;
        undoText.setText(n == 1 ? "Removed 1 favorite" : "Removed " + n + " favorites");
        handler.postDelayed(hideUndo, UNDO_SHOWN);
    }

    private void showHistory() {
        Map<String, String> names = new HashMap<>();
        for (Cleanup.Photo p : viewed().photos) if (p.sha != null) names.put(p.sha, p.name());
        StringBuilder s = new StringBuilder();
        int shown = 0;
        for (FavoriteLog.Entry e : Favorites.history(this)) {
            if (++shown > 50) { s.append("Older changes are not shown."); break; }
            s.append(when(e.at / 1000)).append("  ·  ").append(e.added ? "added " : "removed ").append(e.shas.size())
                    .append(e.where == FavoriteLog.Where.EXAMINE ? " in Examine" : e.where == FavoriteLog.Where.VIEWER ? " from the photo view"
                            : e.where == FavoriteLog.Where.CLEAR_MONTH ? " with Clear this month's favorites" : " with Undo");
            for (int i = 0; i < Math.min(3, e.shas.size()); i++) {
                String name = names.get(e.shas.get(i));
                s.append("\n    ").append(name == null ? "a file not in the current list" : name);
            }
            if (e.shas.size() > 3) s.append("\n    and ").append(e.shas.size() - 3).append(" more");
            s.append("\n\n");
        }
        if (shown == 0) s.append("No change recorded yet. Changes made before this version are not here.");
        new AlertDialog.Builder(this).setTitle("Favorite changes").setMessage(s).setPositiveButton("Close", null).show();
    }

    // ---- one photo

    private String reason(Cleanup.Photo p) {
        if (p.why == Cleanup.Why.BACKED_UP) {
            StringBuilder s = new StringBuilder("✓ Backed up: verified by the gallery server, and a second copy:");
            for (Map.Entry<String, Long> c : Cleanup.secondCopies(p.copies).entrySet())
                s.append("\n").append(c.getKey()).append(", read ").append(when(c.getValue()));
            Long own = p.copies.get(Cleanup.galleryDisk);
            if (own != null && own > 0) s.append("\nGallery disk reread ").append(when(own));
            return s.toString();
        }
        String step = Cleanup.step(p.why);
        if (Cleanup.savedOnce(p.why)) return "Saved on server: one copy, verified. No second copy is confirmed, so keep it on the phone.";
        return "↑ Not backed up yet: " + step + "." + (Cleanup.inProgress(p.why) ? "\n" + waitingText() : "");
    }

    /** What to expect while the server side works. No time is promised. */
    private String waitingText() {
        if (!Config.enabled(this)) return "Backup is off, so the app is not checking.";
        if (Config.paused(this)) return "Checks are paused by the server.";
        String s = Inventory.slow
                ? "This is taking longer than usual: a disk or server may be unavailable. The app keeps checking, less often."
                : "Nothing for you to do. This can take up to about an hour, longer if a disk or server is unavailable.";
        long next = Inventory.nextCheckAt;
        if (next > System.currentTimeMillis()) s += "\nNext automatic check around "
                + android.text.format.DateFormat.getTimeFormat(this).format(new Date(next)) + " (later if the phone is asleep).";
        return s;
    }

    private void view(Cleanup.Photo p) {
        Dialog d = new Dialog(this, android.R.style.Theme_DeviceDefault_NoActionBar);
        LinearLayout c = column();
        c.setBackgroundColor(BG);
        c.setPadding(dp(12), dp(12), dp(12), dp(12));
        c.setFitsSystemWindows(true);
        c.addView(text(p.name() + "  ·  " + size(p.size), 14, INK));
        PlayerBar bar = p.video() ? new PlayerBar(this) : null;
        if (p.video()) {
            VideoView video = new VideoView(this);
            video.setVideoPath(p.path);
            video.setOnPreparedListener(x -> {
                video.start();
                bar.attach(video);
            });
            video.setOnErrorListener((x, a, b) -> { toast("This video cannot be played here."); return true; });
            FrameLayout frame = new FrameLayout(this);
            frame.addView(video, new FrameLayout.LayoutParams(-1, -1, Gravity.CENTER));
            frame.setOnClickListener(v -> bar.toggle());
            c.addView(frame, new LinearLayout.LayoutParams(-1, 0, 1));
            c.addView(bar);
            d.setOnDismissListener(x -> bar.detach());
        } else {
            ImageView image = new ImageView(this);
            image.setScaleType(ImageView.ScaleType.FIT_CENTER);
            Thumbs.load(image, p, 1600);
            c.addView(image, new LinearLayout.LayoutParams(-1, 0, 1));
        }
        c.addView(note(reason(p), !p.backedUp() && !Cleanup.savedOnce(p.why)));
        if (p.sha != null) c.addView(actions(pill("Check backup health", false, v -> new CheckDialog(this, p, viewed().replicas.keySet(), noVideoDisks()).show())));
        Button close = pill("Close", false, v -> d.dismiss());
        if (p.sha == null) c.addView(actions(close));
        else {
            boolean kept = p.favorite(Favorites.all(this));
            Button keep = pill(kept ? "Remove favorite" : "♡ Keep on phone", !kept, v -> {
                favorite(Collections.singletonList(p.sha), !kept, FavoriteLog.Where.VIEWER);
                d.dismiss();
                render();
            });
            if (!p.removable(Favorites.all(this)) || !PhoneTrash.supported()) c.addView(actions(close, keep));
            else {
                c.addView(actions(close, keep));
                c.addView(actions(pill("Move to Trash", false, v -> new AlertDialog.Builder(this)
                    .setTitle("Move to the phone's Trash?")
                    .setMessage(p.name() + " (" + size(p.size) + ") has two backup copies. It is read again first, then Android asks once more. "
                            + "Android keeps it about 30 days; restore it from Gallery, Phone Trash. Backups are not touched.")
                    .setPositiveButton("Move to Trash", (x, w) -> { d.dismiss(); moveToTrash("", Collections.singletonList(p)); })
                    .setNegativeButton("Cancel", null).show())));
            }
        }
        d.setContentView(c);
        d.show();
    }

    // ---- Backup

    private void showBackup(Inventory.Report r) {
        if (needsSetup()) return;
        Map<Cleanup.Why, Integer> why = new EnumMap<>(Cleanup.Why.class);
        for (Cleanup.Photo p : r.photos) why.merge(p.why, 1, Integer::sum);
        int ok = why.containsKey(Cleanup.Why.BACKED_UP) ? why.get(Cleanup.Why.BACKED_UP) : 0;
        LinearLayout c = card(above);
        int once = why.containsKey(Cleanup.Why.SECOND_UNKNOWN) ? why.get(Cleanup.Why.SECOND_UNKNOWN) : 0;
        c.addView(heading(Cleanup.headline(ok, once, r.photos.size())));
        ProgressBar bar = new ProgressBar(this, null, android.R.attr.progressBarStyleHorizontal);
        bar.setMax(Math.max(1, r.photos.size()));
        bar.setProgress(ok == 0 ? once : ok); // follows the headline
        c.addView(bar);
        for (Map.Entry<Cleanup.Why, Integer> e : why.entrySet())
            if (e.getKey() != Cleanup.Why.BACKED_UP)
                c.addView(text(Cleanup.files(e.getValue()) + ": " + Cleanup.step(e.getKey()), 14, DIM));
        for (Cleanup.Why w : why.keySet())
            if (Cleanup.inProgress(w)) {
                c.addView(note(waitingText(), Inventory.slow));
                break;
            }
        Inventory.Report live = Inventory.report;
        if (live.phase.equals("uploading")) c.addView(text("Uploading " + live.uploaded + "/" + live.toUpload, 14, ACCENT));
        else if (!live.phase.equals("done")) c.addView(text("Check: " + live.phase, 14, DIM));
        if (!live.uploadNote.isEmpty()) c.addView(text(live.uploadNote, 14, WARN));
        c.addView(pill("Check again", false, v -> {
            if (Config.enabled(this)) BackupService.start(this, BackupService.SCAN);
        }));

        showDisks(r);

        c = card(above);
        c.addView(heading("What to back up"));
        c.addView(box("Upload what is ticked (untick to pause)", Config.uploads(this), true,
                on -> UploadChoice.uploads(this, on, this::redraw)));
        Selection selection = Config.selection(this);
        int base = Config.selectionRevision(this);
        if (!Config.uploads(this)) c.addView(note(selection.isEmpty() ? "Nothing is ticked. Tick months below, then switch uploading on."
                : "Uploading is off: switch it on above to start.", false));
        for (Inventory.FolderReport f : r.folders) {
            c.addView(heading(f.path));
            tick(c, selection, base, f.path, Selection.ALL, "Whole folder, including future files");
            for (Map.Entry<String, Core.Count> m : f.summary.months.entrySet())
                if (Selection.validPeriod(m.getKey()))
                    tick(c, selection, base, f.path, m.getKey(), monthName(m.getKey()) + " · " + m.getValue().files
                            + " files · " + size(m.getValue().bytes));
        }
        c.addView(box("Also use mobile data", Config.useMobile(this), true, on -> {
            Config.prefs(this).edit().putBoolean("mobile", on).apply();
            if (Config.enabled(this)) BackupService.start(this, BackupService.START);
            redraw();
        }));
        c.addView(text("Add folders and tick whole years in the technical view (Settings).", 12, DIM));
    }

    /** Every disk the hub knows of: what share of this phone each holds, and since when that is known. */
    private void showDisks(Inventory.Report r) {
        LinearLayout c = card(above);
        c.addView(heading("Where your copies are"));
        c.addView(text("Gallery server: " + State.connection, 13, DIM));
        for (Cleanup.Disk d : Cleanup.disks(r.photos, r.replicas, finished() != null, r.noVideos)) {
            LinearLayout line = row();
            line.setPadding(0, dp(10), 0, dp(2));
            line.addView(heading(d.gallery ? "Server" : d.name), weight());
            line.addView(heading(d.percent() < 0 ? "unknown" : d.percent() + "%"));
            c.addView(line);
            c.addView(meter(d.percent()));
            String more;
            if (finished() == null) more = "Still checking.";
            else if (d.gallery) more = d.have + " of " + Cleanup.files(d.total) + " verified by the server"
                    + (d.rechecking > 0 ? "\nRechecking " + Cleanup.files(d.rechecking) + ": they count again once confirmed" : "")
                    + (d.reportAt <= 0 ? "\nNo separate reread of this disk in the app"
                    : "\n" + d.reread + " reread from the disk" + (d.oldest > 0 ? ", " + when(d.oldest) + " or later" : ""));
            else if (!d.known) more = "No report from this disk, so what it holds is not known.";
            else more = d.have + " of " + Cleanup.files(d.total) + (d.oldest > 0 ? ", read " + when(d.oldest) + " or later" : "")
                    + "\nReport of " + when(d.reportAt);
            if (d.skipsVideos) more += "\nVideos are not copied to this disk"
                    + (d.notKept > 0 ? ": " + Cleanup.files(d.notKept) + " on this phone not counted" : "");
            c.addView(text(more, 13, DIM));
        }
        TextView end = text("Share of the files on this phone. It is what was true at those times, not whether a disk is connected now.", 12, DIM);
        end.setPadding(0, dp(10), 0, 0);
        c.addView(end);
    }

    /** A thin bar; empty and grey when the share is unknown (percent < 0). */
    private View meter(int percent) {
        LinearLayout track = row();
        track.setBackground(rounded(LINE, 4));
        track.setClipToOutline(true);
        int filled = Math.max(0, percent);
        View done = new View(this);
        done.setBackgroundColor(ACCENT);
        track.addView(done, new LinearLayout.LayoutParams(0, -1, filled));
        track.addView(new View(this), new LinearLayout.LayoutParams(0, -1, 100 - filled));
        track.setLayoutParams(new LinearLayout.LayoutParams(-1, dp(7)));
        return track;
    }

    private void tick(LinearLayout into, Selection selection, int base, String path, String period, String label) {
        Selection.Mark mark = selection.mark(path, period);
        into.addView(box(label, mark == Selection.Mark.ON || mark == Selection.Mark.COVERED, mark != Selection.Mark.COVERED,
                on -> UploadChoice.choose(this, path, period, on, base, this::redraw)));
    }

    private interface Choice { void made(boolean on); }

    private CheckBox box(String label, boolean checked, boolean enabled, Choice choice) {
        CheckBox b = new CheckBox(this);
        b.setText(label);
        b.setTextColor(enabled ? INK : DIM);
        b.setButtonTintList(android.content.res.ColorStateList.valueOf(enabled ? ACCENT : DIM));
        b.setPadding(dp(8), dp(8), 0, dp(8));
        b.setChecked(checked);
        b.setEnabled(enabled);
        b.setOnClickListener(v -> choice.made(b.isChecked())); // taps only
        return b;
    }

    // ---- Settings

    private void showSettings(Inventory.Report r) {
        title.setText("Settings");
        showBackup(r);
        LinearLayout c = card(above);
        c.addView(heading("Cleanup"));
        c.addView(text("Favorites: " + Favorites.all(this).size() + ". They are never suggested for removal.", 14, DIM));
        c.addView(box("Only suggest months that ended more than 30 days ago", onlyOld(), true, on -> {
            Config.prefs(this).edit().putBoolean("cleanupOnlyOld", on).apply();
            redraw();
        }));
        c.addView(pill("Show favorite changes", false, v -> showHistory()));
        c = card(above);
        c.addView(heading("Connection"));
        c.addView(text(Config.enabled(this) ? "Gallery server: " + State.connection : "Backup is off", 14, DIM));
        c.addView(text(android.os.Build.MODEL + " · " + Core.androidSummary(android.os.Build.VERSION.RELEASE, android.os.Build.VERSION.SDK_INT)
                + "\nPhoto access: " + (Config.canReadFiles(this) ? "allowed" : "not allowed yet"), 14, DIM));
        c = card(above);
        c.addView(heading("Technical view"));
        c.addView(text("Server settings, folders and check details.", 14, DIM));
        c.addView(pill("Open technical view", true, v -> technical()));
    }

    private void technical() { startActivity(new Intent(this, MainActivity.class)); }

    /** The file on this phone with this content, as the last check saw it, or null. */
    Cleanup.Photo onPhone(String sha) {
        for (Cleanup.Photo p : viewed().photos) if (sha.equals(p.sha)) return p;
        return null;
    }

    Collection<String> reportedDisks() { return viewed().replicas.keySet(); }
    Set<String> noVideoDisks() { return viewed().noVideos; }

    /** Every hashed file of the last finished check, or null while there is none. */
    List<Purge.Local> phoneFiles() {
        Inventory.Report r = finished();
        if (r == null) return null;
        List<Purge.Local> out = new ArrayList<>();
        for (Cleanup.Photo p : r.photos) if (p.sha != null) out.add(new Purge.Local(p.path, p.sha, p.size));
        return out;
    }

    // ---- the grid, which only builds the rows on screen

    /** Rows are month headings (String) or up to three photos (List). */
    private final class Grid extends BaseAdapter {
        final ListView list;
        private List<Object> rows = new ArrayList<>();
        private Set<String> favorites = new HashSet<>();
        private boolean choosing;
        boolean sizes; // show each file's size

        Grid(Context c) {
            list = new ListView(c);
            list.setDivider(null);
            list.setSelector(android.R.color.transparent);
            list.setAdapter(this);
        }

        void show(List<Object> rows, Set<String> favorites, boolean choosing) {
            this.rows = rows;
            this.favorites = favorites;
            this.choosing = choosing;
            notifyDataSetChanged(); // keeps the scroll position
        }

        @Override public int getCount() { return rows.size(); }
        @Override public Object getItem(int i) { return rows.get(i); }
        @Override public long getItemId(int i) { return i; }
        @Override public int getViewTypeCount() { return 2; }
        @Override public int getItemViewType(int i) { return rows.get(i) instanceof String ? 0 : 1; }
        @Override public boolean areAllItemsEnabled() { return false; }
        @Override public boolean isEnabled(int i) { return false; } // the cells take the taps

        @Override public View getView(int i, View old, ViewGroup parent) {
            if (rows.get(i) instanceof String) {
                TextView t = old instanceof TextView ? (TextView) old : heading("");
                t.setText((String) rows.get(i));
                t.setPadding(dp(12), dp(14), dp(12), dp(6));
                return t;
            }
            LinearLayout line = (LinearLayout) old;
            if (line == null) {
                line = HomeActivity.this.row();
                line.setPadding(dp(6), 0, dp(6), 0);
                int side = (getResources().getDisplayMetrics().widthPixels - dp(12)) / COLUMNS;
                for (int n = 0; n < COLUMNS; n++) line.addView(new Cell(HomeActivity.this), new LinearLayout.LayoutParams(0, side, 1));
            }
            List<?> photos = (List<?>) rows.get(i);
            for (int n = 0; n < COLUMNS; n++)
                ((Cell) line.getChildAt(n)).bind(n < photos.size() ? (Cleanup.Photo) photos.get(n) : null, favorites, choosing, sizes);
            return line;
        }
    }

    private final class Cell extends FrameLayout {
        private final ImageView image;
        private final TextView badge, heart, video, tag;
        private final View frame;

        Cell(Context c) {
            super(c);
            setPadding(dp(2), dp(2), dp(2), dp(2));
            image = new ImageView(c);
            image.setScaleType(ImageView.ScaleType.CENTER_CROP);
            image.setBackgroundColor(CARD);
            addView(image, new LayoutParams(-1, -1));
            frame = new View(c);
            addView(frame, new LayoutParams(-1, -1));
            badge = corner(Gravity.BOTTOM | Gravity.START);
            heart = corner(Gravity.TOP | Gravity.END);
            video = corner(Gravity.BOTTOM | Gravity.END);
            video.setText("▶");
            video.setBackground(oval(0x99000000));
            tag = text("", 12, Color.WHITE);
            tag.setPadding(dp(6), dp(1), dp(6), dp(1));
            tag.setBackground(rounded(0xb0000000, 8));
            LayoutParams corner = new LayoutParams(-2, -2, Gravity.TOP | Gravity.START);
            corner.setMargins(dp(4), dp(4), 0, 0);
            addView(tag, corner);
        }

        private TextView corner(int gravity) {
            TextView t = text("", 13, Color.WHITE);
            t.setGravity(Gravity.CENTER);
            t.setTypeface(Typeface.DEFAULT_BOLD);
            LayoutParams at = new LayoutParams(dp(24), dp(24), gravity);
            at.setMargins(dp(4), dp(4), dp(4), dp(4));
            addView(t, at);
            return t;
        }

        void bind(Cleanup.Photo p, Set<String> favorites, boolean choosing, boolean sizes) {
            setVisibility(p == null ? INVISIBLE : VISIBLE);
            if (p == null) return;
            Thumbs.load(image, p, dp(130));
            // yes or no, once the server has answered; no badge while still unknown
            badge.setVisibility(p.why == Cleanup.Why.NOT_CHECKED ? GONE : VISIBLE);
            boolean savedOnce = Cleanup.savedOnce(p.why); // done uploading, but no check mark: one copy
            badge.setText(p.backedUp() ? "✓" : savedOnce ? "1" : p.why == Cleanup.Why.REMOVED ? "–" : "↑");
            GradientDrawable b = oval(p.backedUp() ? YES : savedOnce ? ONE : NO);
            b.setStroke(dp(1), Color.WHITE);
            badge.setBackground(b);
            boolean kept = p.favorite(favorites);
            boolean offer = choosing && !kept && p.backedUp() && p.sha != null;
            heart.setVisibility(kept || offer ? VISIBLE : GONE);
            heart.setText(kept ? "♥" : "♡");
            heart.setTextColor(kept ? HEART : Color.WHITE);
            heart.setBackground(oval(kept ? Color.WHITE : 0x88000000));
            GradientDrawable ring = new GradientDrawable();
            ring.setColor(Color.TRANSPARENT);
            ring.setStroke(choosing && kept ? dp(3) : 0, HEART);
            frame.setBackground(ring);
            video.setVisibility(p.video() ? VISIBLE : GONE);
            tag.setVisibility(sizes ? VISIBLE : GONE);
            if (sizes) tag.setText(size(p.size));
            setContentDescription((p.video() ? "Video " : "Photo ") + p.name()
                    + (p.why == Cleanup.Why.NOT_CHECKED ? ", being checked" : p.backedUp() ? ", backed up"
                    : savedOnce ? ", saved on server, one copy" : ", not backed up")
                    + (kept ? ", favorite" : "") + (sizes ? ", " + size(p.size) : ""));
            setOnClickListener(v -> {
                // while choosing, a tap keeps or releases; anything else opens the photo and says why
                if (choosing && p.sha != null && (p.backedUp() || kept)) {
                    favorite(Collections.singletonList(p.sha), !kept, FavoriteLog.Where.EXAMINE);
                    render();
                } else view(p);
            });
            setOnLongClickListener(v -> { view(p); return true; });
        }
    }

    // ---- small view helpers

    private static GradientDrawable oval(int color) {
        GradientDrawable d = new GradientDrawable();
        d.setShape(GradientDrawable.OVAL);
        d.setColor(color);
        return d;
    }

    GradientDrawable rounded(int color, int radius) {
        GradientDrawable d = new GradientDrawable();
        d.setColor(color);
        d.setCornerRadius(dp(radius));
        return d;
    }

    LinearLayout column() {
        LinearLayout l = new LinearLayout(this);
        l.setOrientation(LinearLayout.VERTICAL);
        return l;
    }

    private LinearLayout row() { return new LinearLayout(this); }

    private static LinearLayout.LayoutParams weight() { return new LinearLayout.LayoutParams(0, -2, 1); }

    TextView text(String s, int sp, int color) {
        TextView t = new TextView(this);
        t.setText(s);
        t.setTextSize(sp);
        t.setTextColor(color);
        return t;
    }

    TextView heading(String s) {
        TextView t = text(s, 16, INK);
        t.setTypeface(Typeface.DEFAULT_BOLD);
        t.setPadding(0, dp(4), 0, dp(2));
        return t;
    }

    TextView note(String s, boolean warning) {
        TextView t = text(s, 14, warning ? WARN : INK);
        t.setBackground(rounded(warning ? WARN_SOFT : SOFT, 12));
        t.setPadding(dp(12), dp(9), dp(12), dp(9));
        LinearLayout.LayoutParams at = new LinearLayout.LayoutParams(-1, -2);
        at.setMargins(0, dp(6), 0, dp(2));
        t.setLayoutParams(at);
        return t;
    }

    private LinearLayout card(LinearLayout into) {
        LinearLayout c = column();
        c.setBackground(rounded(CARD, 16));
        c.setPadding(dp(16), dp(14), dp(16), dp(14));
        LinearLayout.LayoutParams at = new LinearLayout.LayoutParams(-1, -2);
        at.topMargin = dp(12);
        into.addView(c, at);
        return c;
    }

    Button pill(String label, boolean primary, View.OnClickListener tap) {
        Button b = new Button(this);
        b.setText(label);
        b.setAllCaps(false);
        b.setMinWidth(0);
        b.setMinimumWidth(0);
        b.setPadding(dp(16), 0, dp(16), 0);
        b.setTextSize(14);
        b.setMinHeight(0);
        b.setMinimumHeight(0);
        b.setStateListAnimator(null);
        b.setOnClickListener(tap);
        paint(b, primary);
        LinearLayout.LayoutParams at = new LinearLayout.LayoutParams(-2, dp(42));
        at.setMargins(0, dp(10), 0, dp(4));
        b.setLayoutParams(at);
        return b;
    }

    /** Filled for the main action, outlined for the others. */
    private void paint(Button b, boolean primary) {
        GradientDrawable shape = rounded(primary ? ACCENT : Color.TRANSPARENT, 20);
        if (!primary) shape.setStroke(dp(1), LINE);
        b.setBackground(shape);
        b.setTextColor(primary ? ON_ACCENT : INK);
    }

    /** A row of equally wide buttons with even gaps. */
    LinearLayout actions(Button... buttons) {
        LinearLayout line = row();
        line.setPadding(0, dp(12), 0, dp(4));
        for (int i = 0; i < buttons.length; i++) {
            LinearLayout.LayoutParams at = new LinearLayout.LayoutParams(0, dp(42), 1);
            if (i > 0) at.setMarginStart(dp(10));
            line.addView(buttons[i], at);
        }
        return line;
    }

    static String monthName(String id) {
        if (!id.matches("\\d{4}-\\d\\d")) return id;
        Calendar c = new GregorianCalendar(Integer.parseInt(id.substring(0, 4)), Integer.parseInt(id.substring(5)) - 1, 1);
        return new java.text.SimpleDateFormat("MMMM yyyy", Locale.ENGLISH).format(c.getTime());
    }

    private String when(long seconds) {
        return android.text.format.DateUtils.formatDateTime(this, seconds * 1000, android.text.format.DateUtils.FORMAT_SHOW_DATE
                | android.text.format.DateUtils.FORMAT_SHOW_TIME | android.text.format.DateUtils.FORMAT_ABBREV_MONTH);
    }

    String size(long bytes) { return android.text.format.Formatter.formatShortFileSize(this, bytes); }

    int dp(int n) { return (int) (n * getResources().getDisplayMetrics().density); }

    private void toast(String s) { Toast.makeText(this, s, Toast.LENGTH_SHORT).show(); }
}
