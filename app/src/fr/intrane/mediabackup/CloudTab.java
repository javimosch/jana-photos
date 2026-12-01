package fr.intrane.mediabackup;

import android.app.AlertDialog;
import android.app.Dialog;
import android.graphics.Color;
import android.graphics.Typeface;
import android.os.Handler;
import android.os.Looper;
import android.view.Gravity;
import android.view.View;
import android.view.ViewGroup;
import android.widget.*;
import java.io.IOException;
import java.util.*;

/**
 * The Backups tab: what the gallery holds, a page at a time, and Trash. The
 * administrator can ask there for permanent removal. Phone files are deleted only
 * through Purge.
 */
final class CloudTab {
    private final HomeActivity home;
    private final Cloud.Feed feed = new Cloud.Feed();
    private final LinearLayout view, controls;
    private final ListView list;
    private final TextView status;
    private final Rows adapter = new Rows();
    private List<Object> rows = new ArrayList<>();
    private final LinearLayout bar; // under the list: selection, Undo or Restore all
    private final Cloud.Picks picks = new Cloud.Picks();
    private boolean selecting, inTrash;
    private int trashCount = -1;      // -1: the server has no Trash, or has not said yet
    private CloudClient.Trash trash;  // what Trash holds; null while loading
    private String trashProblem;
    private boolean busy;             // a change is on its way
    private boolean stale;            // the list must be loaded again
    private List<Cloud.Item> undoItems;
    private List<Cloud.Taken> undoTaken;
    private int undoGeneration;
    private Purge.State removal;       // null: the server offers no permanent removal
    private boolean deletingOnPhone;
    private final Runnable watchRemoval = this::loadRemoval;
    private final Handler later = new Handler(Looper.getMainLooper());
    private boolean queueOpen;        // the "being deleted" section is unfolded
    private int queueAt;              // where it was scrolled to: it is rebuilt when the state is asked again
    private int quickLooks; // how often it asked again while the gallery copy was being checked
    private final Runnable forgetUndo = () -> { undoItems = null; update(); };

    CloudTab(HomeActivity home) {
        this.home = home;
        view = home.column();
        controls = home.column();
        controls.setPadding(home.dp(10), 0, home.dp(10), 0);
        view.addView(controls);
        list = new ListView(home);
        list.setDivider(null);
        list.setSelector(android.R.color.transparent);
        status = home.text("", 14, HomeActivity.DIM);
        status.setGravity(Gravity.CENTER);
        status.setPadding(home.dp(16), home.dp(18), home.dp(16), home.dp(18));
        status.setOnClickListener(v -> {
            if (inTrash) {
                if (trashProblem != null) loadTrash();
                return;
            }
            if (feed.problem == null) return;
            feed.retry();
            more();
        });
        list.addFooterView(status, null, false);
        list.setAdapter(adapter);
        list.setOnScrollListener(new AbsListView.OnScrollListener() {
            @Override public void onScrollStateChanged(AbsListView v, int state) { }
            @Override public void onScroll(AbsListView v, int first, int visible, int total) {
                if (!inTrash && !rows.isEmpty() && Cloud.Feed.near(first + visible, rows.size())) more();
            }
        });
        view.addView(list, new LinearLayout.LayoutParams(-1, 0, 1));
        bar = home.column();
        bar.setBackgroundColor(HomeActivity.SOFT);
        view.addView(bar);
    }

    View view() { return view; }

    /** Called when the tab comes on screen. What was loaded stays until the choice changes or Refresh. */
    void shown() {
        if (feed.problem != null) feed.retry();
        update();
        loadRemoval(); // what was confirmed on this phone is carried out when the disks are done
        if (inTrash) loadTrash();
        else if (stale) choose(feed.choice.mine, feed.choice.kind, feed.choice.bySize);
        else if (feed.items.isEmpty()) more();
    }

    /** true if Back was used here: to leave Trash or to stop selecting. */
    boolean back() {
        if (inTrash && selecting) select(false);
        else if (inTrash) leaveTrash();
        else if (selecting) select(false);
        else return false;
        return true;
    }

    private void select(boolean on) {
        selecting = on;
        picks.clear();
        if (on) undoItems = null;
        update();
    }

    private void choose(boolean mine, Cleanup.Kind kind, boolean bySize) {
        feed.choose(new Cloud.Choice(mine, kind, bySize));
        stale = false;
        picks.clear();
        undoItems = null;
        update();
        list.setSelection(0);
        more();
    }

    private void more() {
        String query = feed.want();
        if (query == null) return;
        int asked = feed.generation;
        status.setText("Loading…");
        new Thread(() -> {
            try {
                CloudClient.Page p = CloudClient.list(home, query);
                home.runOnUiThread(() -> {
                    feed.arrived(asked, p.items, p.next, p.total, p.mine);
                    trashCount = p.trash;
                    update();
                });
            } catch (IOException | RuntimeException e) {
                int code = e instanceof CloudClient.Refused ? ((CloudClient.Refused) e).status : -1;
                String why = code >= 0 ? e.getMessage() : "No connection to the server.";
                home.runOnUiThread(() -> {
                    if (asked != feed.generation) return;
                    if (code == 404 && feed.choice.mine) { // no folders of one's own, or no browsing at all: Everyone tells which
                        feed.mine = "";
                        choose(false, feed.choice.kind, feed.choice.bySize);
                        return;
                    }
                    feed.failed(asked, code == 404 ? "The server doesn’t offer browsing yet." : why);
                    update();
                });
            }
        }, "cloud-list").start();
    }

    private void update() {
        controls.removeAllViews();
        bar.removeAllViews();
        if (inTrash) updateTrash();
        else updateBrowse();
        adapter.notifyDataSetChanged();
        bar.setVisibility(bar.getChildCount() == 0 ? View.GONE : View.VISIBLE);
    }

    private void updateBrowse() {
        Cloud.Choice c = feed.choice;
        LinearLayout first = new LinearLayout(home);
        first.setPadding(0, 0, 0, home.dp(8));
        if (!"".equals(feed.mine)) home.chip(first, "Mine", c.mine, v -> choose(true, c.kind, c.bySize));
        home.chip(first, "Everyone", !c.mine, v -> choose(false, c.kind, c.bySize));
        home.chip(first, "⟳ Refresh", false, v -> choose(c.mine, c.kind, c.bySize));
        controls.addView(first);
        LinearLayout second = new LinearLayout(home);
        String[] kinds = {"All types", "Photos", "Videos"};
        for (Cleanup.Kind k : Cleanup.Kind.values()) home.chip(second, kinds[k.ordinal()], c.kind == k, v -> choose(c.mine, k, c.bySize));
        home.chip(second, c.bySize ? "↓ Largest" : "↓ Newest", c.bySize, v -> choose(c.mine, c.kind, !c.bySize));
        HorizontalScrollView sideways = new HorizontalScrollView(home);
        sideways.setHorizontalScrollBarEnabled(false);
        sideways.addView(second);
        controls.addView(sideways);
        LinearLayout third = new LinearLayout(home);
        third.setGravity(Gravity.CENTER_VERTICAL);
        third.setPadding(0, home.dp(8), 0, 0);
        third.addView(home.text(feed.total <= 0 ? "" : String.format(Locale.US, "%,d %s", feed.total,
                c.mine ? "under " + feed.mine : "in the gallery"), 12, HomeActivity.DIM), new LinearLayout.LayoutParams(0, -2, 1));
        if (trashCount >= 0) {
            home.chip(third, selecting ? "Cancel" : "Select", selecting, v -> select(!selecting));
            home.chip(third, "🗑 " + trashCount, false, v -> openTrash());
        }
        controls.addView(third);

        rows = Cloud.rows(feed.items, c.bySize);
        status.setText(feed.problem != null ? feed.problem + "\nTap to try again." : feed.loading ? "Loading…"
                : feed.done ? feed.items.isEmpty() ? "Nothing here." : "That is all." : "");
        if (selecting) {
            Button move = home.pill("Move to Trash", picks.size() > 0, v -> ask(picks.all(), null));
            move.setEnabled(picks.size() > 0 && !busy);
            barLine(busy ? "Moving…" : picks.size() + " selected", move);
        } else if (undoItems != null) {
            Button undo = home.pill("Undo", true, v -> undo());
            undo.setEnabled(!busy);
            barLine(undoItems.size() + " moved to Trash", undo);
        }
    }

    private void barLine(String words, Button button) {
        LinearLayout line = new LinearLayout(home);
        line.setGravity(Gravity.CENTER_VERTICAL);
        line.setPadding(home.dp(16), 0, home.dp(10), home.dp(6));
        line.addView(home.text(words, 14, HomeActivity.INK), new LinearLayout.LayoutParams(0, -2, 1));
        line.addView(button);
        bar.addView(line);
    }

    // ---- Trash

    private void openTrash() {
        view.removeCallbacks(forgetUndo);
        inTrash = true;
        selecting = false;
        picks.clear();
        undoItems = null;
        trash = null;
        loadTrash();
        list.setSelection(0);
    }

    private void leaveTrash() {
        inTrash = false;
        picks.clear();
        selecting = false;
        if (stale) choose(feed.choice.mine, feed.choice.kind, feed.choice.bySize);
        else {
            update();
            list.setSelection(0);
        }
    }

    private void loadTrash() {
        loadRemoval();
        trashProblem = null;
        update();
        new Thread(() -> {
            try {
                CloudClient.Trash t = CloudClient.trash(home);
                home.runOnUiThread(() -> {
                    trash = t;
                    trashCount = t.total;
                    update();
                });
            } catch (IOException | RuntimeException e) {
                String why = e instanceof CloudClient.Refused ? e.getMessage() : "No connection to the server.";
                home.runOnUiThread(() -> {
                    trash = null;
                    trashProblem = why;
                    update();
                });
            }
        }, "cloud-trash").start();
    }

    private void updateTrash() {
        LinearLayout top = new LinearLayout(home);
        top.setGravity(Gravity.CENTER_VERTICAL);
        home.chip(top, "‹ Back", false, v -> leaveTrash());
        top.addView(home.heading("Trash"));
        controls.addView(top);
        rows = new ArrayList<>();
        if (trash == null) {
            status.setText(trashProblem != null ? trashProblem + "\nTap to try again." : "Loading…");
            return;
        }
        showRemoval();
        // what is being deleted is locked: it is listed above, not offered for restore
        Set<String> locked = removal == null ? new HashSet<>() : removal.shas();
        List<Cloud.Item> shown = new ArrayList<>();
        for (Cloud.Item i : trash.items) if (!locked.contains(i.sha)) shown.add(i);
        if (shown.isEmpty()) {
            status.setText(trash.total == 0 ? "Trash is empty." : "Nothing else in Trash.");
            return;
        }
        controls.addView(home.note((trash.bytes > 0 ? "About " + home.size(trash.bytes) + " in Trash\nNot freed until deleted. "
                + "Deleting would free about this much on each backup copy, not on this phone."
                : "No space to gain: someone else still keeps these.")
                + (trash.kept > 0 ? "\nNot counted: " + trash.kept + " that someone else still keeps." : ""), false));
        rows = Cloud.flat(shown, trash.total > trash.items.size() ? "The latest " + trash.items.size() + " of " + trash.total
                : shown.size() + " in Trash");
        status.setText("");
        if (removal != null && removal.canDelete) {
            LinearLayout line = new LinearLayout(home);
            home.chip(line, selecting ? "Cancel selection" : "Select to delete", selecting, v -> select(!selecting));
            controls.addView(line);
        }
        if (selecting) {
            Button erase = home.pill("Delete now", picks.size() > 0, v -> askDelete(picks.all()));
            erase.setEnabled(picks.size() > 0 && !busy);
            barLine(busy ? "Asking…" : picks.size() + " selected (up to " + Cloud.AT_ONCE_DELETE + ")", erase);
            return;
        }
        Button all = home.pill(trash.total > shown.size() ? "Restore these" : "Restore all", true, v ->
                new AlertDialog.Builder(home, android.R.style.Theme_DeviceDefault_Dialog_Alert)
                        .setTitle("Restore " + shown.size() + (shown.size() == 1 ? " item?" : " items?"))
                        .setMessage("They will show in the gallery again.")
                        .setPositiveButton("Restore", (d, w) -> restore(shown))
                        .setNegativeButton("Cancel", null).show());
        all.setEnabled(!busy);
        barLine(busy ? "Restoring…" : "", all);
    }

    // ---- permanent removal

    /**
     * Asks again soon while something confirmed on this phone waits for the gallery
     * check (so that it goes right away, wherever in the app the person is by then);
     * otherwise now and then while Trash is on screen.
     */
    private void watchAgain(Purge.State s) {
        if (home.isDestroyed()) return;
        Set<String> mine = PurgeConsent.all(home);
        for (Purge.Item i : s.items)
            if (mine.contains(i.sha) && !i.phoneReady && quickLooks < 60) {
                quickLooks++;
                later.postDelayed(watchRemoval, 5000);
                return;
            }
        if (inTrash && view.isAttachedToWindow())
            for (Purge.Item i : s.items)
                if (i.pending()) {
                    later.postDelayed(watchRemoval, 30000);
                    return;
                }
    }

    /** What is being deleted, and what is still on this phone. */
    private void showRemoval() {
        if (removal == null || removal.items.isEmpty()) return;
        List<Purge.Item> active = Purge.queue(removal);
        if (!active.isEmpty()) showQueue(active);
        List<Purge.Local> files = home.phoneFiles();
        if (files == null) return;
        Purge.Phone here = Purge.phone(removal, files, PurgeConsent.all(home), Favorites.all(home));
        if (!here.toAsk.isEmpty()) {
            int n = here.toAsk.size();
            controls.addView(home.note(n + (n == 1 ? " file" : " files") + " being deleted from the backups " + (n == 1 ? "is" : "are")
                    + " still on this phone. Not uploaded again.", true));
            controls.addView(home.pill("Delete from this phone", false, v ->
                    new AlertDialog.Builder(home, android.R.style.Theme_DeviceDefault_Dialog_Alert)
                            .setTitle("Delete from this phone?")
                            .setMessage((n == 1 ? "1 file" : n + " files") + " will be deleted from this phone for good. The backups are "
                                    + "deleting " + (n == 1 ? "it" : "them") + " too, so this may become the last copy.")
                            .setPositiveButton("Delete from phone", (d, w) -> {
                                List<String> shas = new ArrayList<>();
                                for (Purge.Local f : here.toAsk) shas.add(f.sha);
                                PurgeConsent.change(home, shas, true);
                                carryOut();
                            })
                            .setNegativeButton("Keep", null).show()));
        }
        if (!here.favorites.isEmpty())
            controls.addView(home.text(here.favorites.size() + " deleted stay on this phone: favorites.", 12, HomeActivity.WARN));
    }

    private void loadRemoval() {
        later.removeCallbacks(watchRemoval);
        new Thread(() -> {
            try {
                Purge.State s = CloudClient.purge(home);
                home.runOnUiThread(() -> {
                    boolean changed = removal == null || s == null || !s.shas().equals(removal.shas());
                    removal = s;
                    // a confirmation holds only while the server has that removal on record: one whose request
                    // never arrived, or was cancelled, must not delete anything at some later time
                    if (s != null && !busy) PurgeConsent.change(home, Purge.stale(PurgeConsent.all(home), s), false);
                    if (inTrash && changed && trash != null) loadTrashQuietly();
                    update();
                    carryOut();
                    if (s != null) watchAgain(s);
                });
            } catch (IOException | RuntimeException ignored) { // the next visit or Refresh asks again
            }
        }, "cloud-purge").start();
    }

    private void loadTrashQuietly() {
        new Thread(() -> {
            try {
                CloudClient.Trash t = CloudClient.trash(home);
                home.runOnUiThread(() -> { trash = t; trashCount = t.total; update(); });
            } catch (IOException | RuntimeException ignored) { }
        }, "cloud-trash").start();
    }

    /** Deletes what was confirmed on this phone, once every disk is done. */
    private void carryOut() {
        List<Purge.Local> files = home.phoneFiles();
        if (removal == null || files == null || deletingOnPhone) return;
        PurgeConsent.change(home, Purge.spent(removal, files, PurgeConsent.all(home)), false);
        Purge.Phone here = Purge.phone(removal, files, PurgeConsent.all(home), Favorites.all(home));
        if (here.confirmed.isEmpty()) return;
        deletingOnPhone = true;
        new Thread(() -> {
            Purge.Outcome o = Purge.erase(here.confirmed, files);
            if (!o.removed.isEmpty())
                android.media.MediaScannerConnection.scanFile(home.getApplicationContext(), o.removed.toArray(new String[0]), null, null);
            boolean told = o.finished.isEmpty();
            if (!told) try {
                CloudClient.purgeSend(home, "/phone", o.finished);
                told = true;
            } catch (IOException | RuntimeException ignored) { }
            boolean reported = told;
            home.runOnUiThread(() -> {
                // a confirmation is spent once the server knows, or when the file is not what was confirmed
                if (reported) PurgeConsent.change(home, o.finished, false);
                List<String> spent = new ArrayList<>();
                for (Purge.Local f : here.confirmed) if (!o.finished.contains(f.sha)) spent.add(f.sha);
                PurgeConsent.change(home, spent, false);
                deletingOnPhone = false;
                if (o.deleted > 0 || o.changed > 0 || o.failed > 0) {
                    if (Config.enabled(home)) BackupService.start(home, BackupService.SCAN);
                    new AlertDialog.Builder(home, android.R.style.Theme_DeviceDefault_Dialog_Alert).setTitle("This phone")
                            .setMessage(o.deleted + (o.deleted == 1 ? " file deleted." : " files deleted.")
                                    + (o.changed > 0 ? "\n" + o.changed + " kept: no longer the same file." : "")
                                    + (o.failed > 0 ? "\n" + o.failed + " could not be deleted and are kept." : ""))
                            .setPositiveButton("OK", null).show();
                }
                if (reported && !o.finished.isEmpty()) loadRemoval();
            });
        }, "phone-delete").start();
    }

    private void askDelete(List<Cloud.Item> items) {
        if (removal == null || items.isEmpty() || busy) return;
        List<Purge.Local> files = home.phoneFiles();
        if (files == null) {
            Toast.makeText(home, "Wait for the check of this phone to finish.", Toast.LENGTH_LONG).show();
            return;
        }
        Map<String, Long> sizes = new LinkedHashMap<>();
        for (Cloud.Item i : items) sizes.put(i.sha, i.size);
        long bytes = 0;
        for (long n : sizes.values()) bytes += n;
        Set<String> favorites = Favorites.all(home);
        int onPhone = 0, kept = 0;
        boolean whatsapp = false;
        for (Purge.Local f : files) {
            if (!sizes.containsKey(f.sha)) continue;
            if (favorites.contains(f.sha)) kept++;
            else {
                onPhone++;
                whatsapp |= f.path.contains("/com.whatsapp/") || f.path.contains("/WhatsApp/");
            }
        }
        new AlertDialog.Builder(home, android.R.style.Theme_DeviceDefault_Dialog_Alert)
                .setTitle(sizes.size() == 1 ? "Delete now?" : "Delete " + sizes.size() + " items now?")
                .setMessage(Purge.confirmText(sizes.size(), home.size(bytes), Purge.days(removal.graceSeconds), removal.disks,
                        removal.waiting, onPhone, kept, whatsapp))
                .setPositiveButton("Delete now", (d, w) -> startDelete(new ArrayList<>(sizes.keySet())))
                .setNegativeButton("Cancel", null).show();
    }

    private void startDelete(List<String> shas) {
        // recorded here first: if the reply is lost, the confirmation is still known on this phone,
        // and nothing is deleted before the server says every disk is done
        PurgeConsent.change(home, shas, true);
        quickLooks = 0;
        sendRemoval("", shas, () -> select(false), () -> { });
    }

    /** Folded to one line. Unfolded: a picture of each, to see what is about to go and to keep the right one. */
    private void showQueue(List<Purge.Item> active) {
        TextView head = home.note(Purge.queueTitle(queueOpen, active.size()), false);
        head.setTypeface(Typeface.DEFAULT_BOLD);
        head.setContentDescription(active.size() + " being deleted, " + (queueOpen ? "tap to fold" : "tap to see them"));
        head.setOnClickListener(v -> {
            queueOpen = !queueOpen;
            queueAt = 0;
            update();
        });
        controls.addView(head);
        if (!queueOpen) return;
        LinearLayout lines = home.column();
        for (Purge.Item i : active) lines.addView(queueLine(i));
        // a scrolling box of its own: a week of deletions must not push the rest of Trash off the screen
        ScrollView box = new ScrollView(home);
        box.addView(lines);
        box.getViewTreeObserver().addOnScrollChangedListener(() -> {
            if (box.isAttachedToWindow()) queueAt = box.getScrollY();
        });
        int at = queueAt;
        box.post(() -> box.scrollTo(0, at));
        int most = home.getResources().getDisplayMetrics().heightPixels * 2 / 5;
        controls.addView(box, new LinearLayout.LayoutParams(-1, Math.min(most, home.dp(84) * active.size())));
    }

    private View queueLine(Purge.Item i) {
        LinearLayout line = new LinearLayout(home);
        line.setGravity(Gravity.CENTER_VERTICAL);
        line.setPadding(0, home.dp(6), 0, home.dp(6));
        FrameLayout picture = new FrameLayout(home);
        ImageView image = new ImageView(home);
        image.setScaleType(ImageView.ScaleType.CENTER_CROP);
        image.setBackgroundColor(HomeActivity.CARD);
        picture.addView(image, new FrameLayout.LayoutParams(-1, -1));
        // from the gallery's copy: the phone may no longer have one
        CloudThumbs.load(home, image, i.sha, home.dp(72));
        if (i.video) {
            TextView play = home.text("▶", 14, Color.WHITE);
            play.setGravity(Gravity.CENTER);
            play.setBackground(home.rounded(0x99000000, 12));
            picture.addView(play, new FrameLayout.LayoutParams(home.dp(24), home.dp(24), Gravity.CENTER));
        }
        line.addView(picture, new LinearLayout.LayoutParams(home.dp(72), home.dp(72)));
        LinearLayout words = home.column();
        words.setPadding(home.dp(10), 0, home.dp(6), 0);
        words.addView(home.text(i.name, 13, HomeActivity.INK));
        words.addView(home.text(Purge.shortLine(i, date(i.erasableFrom)) + "  ·  " + home.size(i.size), 12, HomeActivity.DIM));
        line.addView(words, new LinearLayout.LayoutParams(0, -2, 1));
        if (removal.canDelete && i.cancellable) line.addView(home.pill("Keep", false, v -> askKeep(i, null)));
        line.setContentDescription("Being deleted: " + i.name + ", tap to look at it");
        line.setOnClickListener(v -> preview(i));
        return line;
    }

    /** The whole photo or video, with where it stands, and Keep it while that is possible. */
    private void preview(Purge.Item i) {
        Cloud.Item item = new Cloud.Item(i.sha, i.size, "", "", i.name, i.video, "", "");
        new CloudViewer(home, item).show("Being deleted.\n" + Purge.progress(i, date(i.erasableFrom)), home.onPhone(i.sha),
                removal != null && removal.canDelete && i.cancellable ? "Keep it" : null, viewer -> askKeep(i, viewer));
    }

    /** viewer, if any, is closed on yes. */
    private void askKeep(Purge.Item i, Dialog viewer) {
        new AlertDialog.Builder(home, android.R.style.Theme_DeviceDefault_Dialog_Alert).setTitle("Keep " + i.name + "?")
                .setMessage("It will not be erased from the backups. It stays in Trash: restore it from there to see it in the gallery again."
                        + (i.phoneDone ? "\n\nThe copy deleted from this phone does not come back by itself." : ""))
                .setPositiveButton("Keep it", (d, w) -> {
                    if (viewer != null) viewer.dismiss();
                    cancelDelete(Collections.singletonList(i.sha));
                })
                .setNegativeButton("Cancel", null).show();
    }

    private String date(long seconds) {
        return android.text.format.DateUtils.formatDateTime(home, seconds * 1000, android.text.format.DateUtils.FORMAT_SHOW_DATE
                | android.text.format.DateUtils.FORMAT_SHOW_TIME | android.text.format.DateUtils.FORMAT_ABBREV_MONTH);
    }

    private void cancelDelete(List<String> shas) {
        sendRemoval("/cancel", shas, () -> PurgeConsent.change(home, shas, false), () -> { });
    }

    private void sendRemoval(String action, List<String> shas, Runnable done, Runnable failed) {
        if (busy) return;
        busy = true;
        update();
        new Thread(() -> {
            String why = null, refusedFor = null;
            try {
                CloudClient.purgeSend(home, action, shas);
            } catch (IOException | RuntimeException e) {
                why = e instanceof CloudClient.Refused ? e.getMessage() : "No connection to the server.";
                if (e instanceof CloudClient.Refused) {
                    int status = ((CloudClient.Refused) e).status;
                    if (status == 403 || status == 409 || status == 400) refusedFor = "refused";
                }
            }
            String problem = why;
            boolean refused = refusedFor != null;
            home.runOnUiThread(() -> {
                busy = false;
                if (problem == null) done.run();
                else {
                    if (refused && action.isEmpty()) PurgeConsent.change(home, shas, false); // surely not recorded
                    failed.run();
                    new AlertDialog.Builder(home, android.R.style.Theme_DeviceDefault_Dialog_Alert).setTitle("Couldn’t confirm that")
                            .setMessage(problem + "\n\nLook in Trash to see what happened.").setPositiveButton("OK", null).show();
                }
                if (inTrash) loadTrash();
                update();
            });
        }, "cloud-purge-send").start();
    }

    // ---- changes

    /** The question before moving to Trash. viewer is closed on yes. */
    private void ask(List<Cloud.Item> items, Dialog viewer) {
        if (items.isEmpty() || busy) return;
        int onPhone = 0, others = 0;
        Set<String> names = new TreeSet<>();
        for (Cloud.Item i : items) {
            if (home.onPhone(i.sha) != null) onPhone++;
            if (feed.mine != null && !feed.mine.isEmpty() && !i.owner.isEmpty() && !i.owner.equals(feed.mine)) {
                others++;
                names.add(i.owner);
            }
        }
        new AlertDialog.Builder(home, android.R.style.Theme_DeviceDefault_Dialog_Alert)
                .setTitle(items.size() == 1 ? "Move to Trash?" : "Move " + items.size() + " items to Trash?")
                .setMessage(Cloud.confirmText(items.size(), onPhone, others, String.join(" and ", names)))
                .setPositiveButton("Move to Trash", (d, w) -> {
                    if (viewer != null) viewer.dismiss();
                    moveToTrash(items);
                })
                .setNegativeButton("Cancel", null).show();
    }

    private void moveToTrash(List<Cloud.Item> items) {
        send(false, items, changed -> {
            selecting = false;
            picks.clear();
            undoTaken = feed.take(items);
            undoItems = items;
            undoGeneration = feed.generation;
            trashCount += changed;
            view.removeCallbacks(forgetUndo);
            view.postDelayed(forgetUndo, 30000);
        });
    }

    private void undo() {
        List<Cloud.Item> items = undoItems;
        List<Cloud.Taken> taken = undoTaken;
        int generation = undoGeneration;
        if (items == null) return;
        send(true, items, changed -> {
            undoItems = null;
            trashCount = Math.max(0, trashCount - changed);
            if (generation == feed.generation) feed.putBack(taken);
            else stale = true;
        });
    }

    private void restore(List<Cloud.Item> items) {
        send(true, items, changed -> {
            stale = true; // restored items belong back in the list
            trash = null;
            trashCount = Math.max(0, trashCount - changed);
            if (inTrash) loadTrash();
        });
    }

    private interface Done { void changed(int how_many); }

    private void send(boolean restore, List<Cloud.Item> items, Done done) {
        if (busy) return;
        busy = true;
        update();
        new Thread(() -> {
            int changed = 0;
            String why = null;
            try {
                for (List<Cloud.Item> batch : Cloud.batches(items)) changed += CloudClient.change(home, restore, batch);
            } catch (IOException | RuntimeException e) {
                why = e instanceof CloudClient.Refused ? e.getMessage() : "No connection to the server.";
            }
            int n = changed;
            String problem = why;
            home.runOnUiThread(() -> {
                busy = false;
                if (problem == null) done.changed(n);
                else {
                    // a lost reply can hide a change that did happen: say so, and look again
                    stale = true;
                    undoItems = null;
                    new AlertDialog.Builder(home, android.R.style.Theme_DeviceDefault_Dialog_Alert).setTitle("Couldn’t confirm that")
                            .setMessage(problem + "\n\nTap Refresh to see what changed.").setPositiveButton("OK", null).show();
                    if (inTrash) loadTrash();
                }
                update();
            });
        }, "cloud-change").start();
    }

    private void open(Cloud.Item i) {
        String owner = i.owner.isEmpty() ? "" : "  ·  " + i.owner;
        String about = (inTrash ? "In Trash. The backup copies are still kept." : "In the gallery") + "  ·  "
                + (i.date.length() >= 10 ? i.date.substring(0, 10) : "date unknown") + owner;
        boolean trashed = inTrash;
        new CloudViewer(home, i).show(about, home.onPhone(i.sha), trashed ? "Restore" : trashCount >= 0 ? "Move to Trash" : null, d -> {
            if (!trashed) ask(Collections.singletonList(i), d);
            else {
                d.dismiss();
                restore(Collections.singletonList(i));
            }
        });
    }

    private final class Rows extends BaseAdapter {
        @Override public int getCount() { return rows.size(); }
        @Override public Object getItem(int i) { return rows.get(i); }
        @Override public long getItemId(int i) { return i; }
        @Override public int getViewTypeCount() { return 2; }
        @Override public int getItemViewType(int i) { return rows.get(i) instanceof String ? 0 : 1; }
        @Override public boolean areAllItemsEnabled() { return false; }
        @Override public boolean isEnabled(int i) { return false; }

        @Override public View getView(int i, View old, ViewGroup parent) {
            if (rows.get(i) instanceof String) {
                TextView t = old instanceof TextView ? (TextView) old : home.heading("");
                String s = (String) rows.get(i);
                t.setText(s.isEmpty() ? "Date unknown" : HomeActivity.monthName(s));
                t.setPadding(home.dp(12), home.dp(14), home.dp(12), home.dp(6));
                return t;
            }
            LinearLayout line = (LinearLayout) old;
            if (line == null) {
                line = new LinearLayout(home);
                line.setPadding(home.dp(6), 0, home.dp(6), 0);
                int side = (home.getResources().getDisplayMetrics().widthPixels - home.dp(12)) / Cloud.COLUMNS;
                for (int n = 0; n < Cloud.COLUMNS; n++) line.addView(new Cell(), new LinearLayout.LayoutParams(0, side, 1));
            }
            List<?> items = (List<?>) rows.get(i);
            for (int n = 0; n < Cloud.COLUMNS; n++) ((Cell) line.getChildAt(n)).bind(n < items.size() ? (Cloud.Item) items.get(n) : null);
            return line;
        }
    }

    private final class Cell extends FrameLayout {
        private final ImageView image;
        private final TextView tag, who, tick;

        Cell() {
            super(home);
            setPadding(home.dp(2), home.dp(2), home.dp(2), home.dp(2));
            image = new ImageView(home);
            image.setScaleType(ImageView.ScaleType.CENTER_CROP);
            image.setBackgroundColor(HomeActivity.CARD);
            addView(image, new LayoutParams(-1, -1));
            tag = label(Gravity.BOTTOM | Gravity.END);
            who = label(Gravity.TOP | Gravity.START);
            tick = label(Gravity.BOTTOM | Gravity.START);
            tick.setText("✓");
            tick.setBackground(home.rounded(HomeActivity.YES, 12));
        }

        private TextView label(int gravity) {
            TextView t = home.text("", 12, Color.WHITE);
            t.setTypeface(Typeface.DEFAULT_BOLD);
            t.setPadding(home.dp(6), home.dp(1), home.dp(6), home.dp(1));
            t.setBackground(home.rounded(0xb0000000, 8));
            LayoutParams at = new LayoutParams(-2, -2, gravity);
            at.setMargins(home.dp(4), home.dp(4), home.dp(4), home.dp(4));
            addView(t, at);
            return t;
        }

        void bind(Cloud.Item i) {
            setVisibility(i == null ? INVISIBLE : VISIBLE);
            if (i == null) return;
            CloudThumbs.load(home, image, i.sha, home.dp(120));
            boolean sizes = feed.choice.bySize && !inTrash;
            tag.setVisibility(i.video || sizes ? VISIBLE : GONE);
            tag.setText((i.video ? "▶ " : "") + home.size(i.size));
            boolean other = (inTrash || !feed.choice.mine) && !i.owner.isEmpty() && !i.owner.equals(feed.mine);
            who.setVisibility(other ? VISIBLE : GONE);
            who.setText(i.owner);
            boolean picked = selecting && picks.has(i);
            tick.setVisibility(picked ? VISIBLE : GONE);
            image.setAlpha(picked ? 0.55f : 1f);
            setContentDescription((i.video ? "Video " : "Photo ") + i.name + ", " + home.size(i.size) + (picked ? ", selected" : ""));
            setOnClickListener(v -> {
                if (!selecting) { open(i); return; }
                if (inTrash && !picks.has(i) && picks.size() >= Cloud.AT_ONCE_DELETE)
                    Toast.makeText(home, "Up to " + Cloud.AT_ONCE_DELETE + " can be deleted at once.", Toast.LENGTH_SHORT).show();
                else if (!picks.toggle(i)) Toast.makeText(home, "Up to " + Cloud.AT_ONCE + " at once.", Toast.LENGTH_SHORT).show();
                update();
            });
        }
    }
}
