package fr.intrane.mediabackup;

import java.io.IOException;
import java.util.*;

/** Browsing what is backed up: which pages to ask for, how they are laid out, and reading a video in parts. Pure Java. */
final class Cloud {
    static final int PAGE = 60, COLUMNS = 3;

    static final class Item {
        final String sha, month, date, name, owner, place;
        final long size;
        final boolean video;
        Item(String sha, long size, String month, String date, String name, boolean video, String owner, String place) {
            this.sha = sha; this.size = size; this.month = month; this.date = date;
            this.name = name; this.video = video; this.owner = owner; this.place = place;
        }
        /** What Trash works on: a content in a folder group. All its copies there are one. */
        String key() { return sha + '|' + place; }
    }

    static final int AT_ONCE = 200; // the most one request moves
    static final int AT_ONCE_DELETE = 20; // the most that can be deleted permanently at once

    /** The items ticked to be moved together. */
    static final class Picks {
        private final LinkedHashMap<String, Item> picked = new LinkedHashMap<>();
        /** false: not added, because that is already as many as can be moved at once. */
        boolean toggle(Item i) {
            if (picked.remove(i.key()) != null) return true;
            if (picked.size() >= AT_ONCE) return false;
            picked.put(i.key(), i);
            return true;
        }
        boolean has(Item i) { return picked.containsKey(i.key()); }
        int size() { return picked.size(); }
        List<Item> all() { return new ArrayList<>(picked.values()); }
        void clear() { picked.clear(); }
    }

    static <T> List<List<T>> batches(List<T> all) {
        List<List<T>> out = new ArrayList<>();
        for (int i = 0; i < all.size(); i += AT_ONCE) out.add(all.subList(i, Math.min(all.size(), i + AT_ONCE)));
        return out;
    }

    /** What the question before moving to Trash says. others: items listed under someone else than this account. */
    static String confirmText(int count, int onPhone, int others, String otherNames) {
        StringBuilder s = new StringBuilder(count == 1
                ? "It will be hidden from the gallery, for everyone. Nothing is erased, and it can be restored from Trash."
                : "They will be hidden from the gallery, for everyone. Nothing is erased, and they can be restored from Trash.");
        if (onPhone > 0) s.append("\n\n").append(count == 1 ? "The copy on this phone stays." : onPhone == 1 ? "1 is also on this phone and stays there."
                : onPhone + " are also on this phone and stay there.");
        if (others > 0) s.append("\n\n").append(count == 1 ? "This one is listed under " + otherNames + "."
                : others + (others == 1 ? " is" : " are") + " listed under " + otherNames + ".");
        return s.toString();
    }

    /** One list under one heading. */
    static List<Object> flat(List<Item> items, String heading) {
        List<Object> out = rows(items, true);
        if (!out.isEmpty()) out.set(0, heading);
        return out;
    }

    /** Where an item was in the list, to put it back with Undo. */
    static final class Taken {
        final int at;
        final Item item;
        Taken(int at, Item item) { this.at = at; this.item = item; }
    }

    static final class Choice {
        final boolean mine, bySize;
        final Cleanup.Kind kind;
        Choice(boolean mine, Cleanup.Kind kind, boolean bySize) { this.mine = mine; this.kind = kind; this.bySize = bySize; }
        /** The cursor is the server's own text; it only has to survive the address. */
        String query(String cursor) {
            return "scope=" + (mine ? "mine" : "family") + "&kind=" + kind.name().toLowerCase(Locale.ROOT)
                    + "&sort=" + (bySize ? "largest" : "newest") + "&limit=" + PAGE
                    + (cursor.isEmpty() ? "" : "&cursor=" + cursor.replaceAll("[^A-Za-z0-9_-]", ""));
        }
    }

    /**
     * The pages of one choice, loaded one at a time as the list is scrolled. Every
     * request carries the generation: an answer to an earlier choice is dropped.
     */
    static final class Feed {
        Choice choice = new Choice(true, Cleanup.Kind.ALL, false);
        final List<Item> items = new ArrayList<>();
        private final Set<String> seen = new HashSet<>();
        private String next = "";
        int generation, total;
        boolean loading, done;
        String problem; // why the last page did not arrive; null if it did
        String mine;    // this account's own folders as the server names them; null until it answered, "" for none

        void choose(Choice c) {
            choice = c;
            generation++;
            items.clear();
            seen.clear();
            next = "";
            total = 0;
            loading = done = false;
            problem = null;
        }

        /** The query to send now, or null if nothing should be sent. */
        String want() {
            if (loading || done || problem != null) return null;
            loading = true;
            return choice.query(next);
        }

        void arrived(int asked, List<Item> page, String following, int count, String own) {
            if (asked != generation) return;
            loading = false;
            // the library can change between pages, and copies in one folder group are one item
            for (Item i : page) if (seen.add(i.key())) items.add(i);
            next = following;
            total = count;
            mine = own;
            done = following.isEmpty();
        }

        /** Takes these out of the list without loading it again, so that the place on screen is kept. */
        List<Taken> take(Collection<Item> gone) {
            Set<String> keys = new HashSet<>();
            for (Item i : gone) keys.add(i.key());
            List<Taken> out = new ArrayList<>();
            for (int at = 0; at < items.size(); at++)
                if (keys.contains(items.get(at).key())) out.add(new Taken(at, items.get(at)));
            for (int n = out.size() - 1; n >= 0; n--) items.remove(out.get(n).at);
            total = Math.max(0, total - out.size());
            return out;
        }

        void putBack(List<Taken> taken) {
            for (Taken t : taken) items.add(Math.min(t.at, items.size()), t.item);
            total += taken.size();
        }

        void failed(int asked, String why) {
            if (asked != generation) return;
            loading = false;
            problem = why;
        }

        void retry() { problem = null; }

        /** True when the rows near the end are on screen. */
        static boolean near(int lastVisibleRow, int rows) { return lastVisibleRow >= rows - 8; }
    }

    /** Rows are headings (String) or up to three items (List). Largest first is one list. */
    static List<Object> rows(List<Item> items, boolean bySize) {
        List<Object> out = new ArrayList<>();
        List<Item> line = null;
        String month = null;
        for (Item i : items) {
            String now = bySize ? "" : i.month;
            if (!now.equals(month)) {
                month = now;
                out.add(bySize ? "Largest first" : now);
                line = null;
            }
            if (line == null || line.size() == COLUMNS) out.add(line = new ArrayList<>());
            line.add(i);
        }
        return out;
    }

    /** Fetches bytes from..from+length-1, all of them or an exception. Called from two threads at once. */
    interface Parts { byte[] get(long from, int length) throws IOException; }

    /**
     * Lets a player read anywhere in a file that is fetched in blocks, and loads the
     * blocks that follow the last read before they are asked for. It never goes more
     * than `ahead` blocks past that read, so a paused video stops fetching. Only the
     * two loader threads touch the network: a reader just waits, and close() frees it
     * at once.
     */
    static final class Blocks {
        static final int BLOCK = 1 << 20, AHEAD = 12, SPARE = 7, LOADERS = 2;
        private final Parts parts;
        private final long size;
        private final int ahead;
        private final LinkedHashMap<Long, byte[]> kept = new LinkedHashMap<>(32, 0.75f, true);
        private final Set<Long> coming = new HashSet<>();
        private final Map<Long, Integer> wanted = new LinkedHashMap<>(); // blocks readers wait for
        private final Map<Long, IOException> failed = new HashMap<>();    // for those readers
        private final List<Thread> loaders = new ArrayList<>();
        private long cursor = -1; // the block read last
        private boolean paused;   // loading ahead failed: wait until a reader gets a block again
        private boolean closed;

        Blocks(Parts parts, long size) { this(parts, size, AHEAD); }

        Blocks(Parts parts, long size, int ahead) {
            this.parts = parts;
            this.size = size;
            this.ahead = ahead;
        }

        /** The most blocks ever held. */
        int limit() { return ahead + 1 + SPARE; }

        synchronized int held() { return kept.size(); }

        /** The number of bytes copied, or -1 at the end. */
        synchronized int read(long position, byte[] into, int offset, int length) throws IOException {
            if (closed) throw new IOException("closed");
            if (position < 0) throw new IOException("bad position");
            if (position >= size) return -1;
            long number = position / BLOCK;
            cursor = number;
            start();
            notifyAll(); // there may be more to load ahead now
            byte[] block = kept.get(number);
            if (block == null) {
                wanted.merge(number, 1, Integer::sum);
                failed.remove(number);
                notifyAll();
                try {
                    while ((block = kept.get(number)) == null) {
                        if (closed) throw new IOException("closed");
                        IOException why = failed.get(number);
                        if (why != null) throw new IOException(why.getMessage(), why);
                        wait();
                    }
                } catch (InterruptedException e) {
                    Thread.currentThread().interrupt();
                    throw new IOException("interrupted", e);
                } finally {
                    if (wanted.merge(number, -1, Integer::sum) == 0) wanted.remove(number);
                }
            }
            int at = (int) (position - number * BLOCK);
            int n = Math.min(length, block.length - at);
            System.arraycopy(block, at, into, offset, n);
            return n;
        }

        /** Nothing more is requested and the memory is let go. A request already under way ends by itself. */
        synchronized void close() {
            closed = true;
            kept.clear();
            notifyAll();
        }

        private void start() {
            if (!loaders.isEmpty()) return;
            for (int i = 0; i < LOADERS; i++) {
                Thread t = new Thread(this::load, "video-parts-" + i);
                t.setDaemon(true);
                loaders.add(t);
                t.start();
            }
        }

        /** What to fetch next: what a reader waits for, else the nearest missing block ahead. -1: nothing. */
        private long next() {
            for (long n : wanted.keySet())
                if (!kept.containsKey(n) && !coming.contains(n) && !failed.containsKey(n)) return n;
            if (paused || cursor < 0) return -1;
            long last = Math.min(cursor + ahead, (size - 1) / BLOCK);
            for (long n = cursor; n <= last; n++)
                if (!kept.containsKey(n) && !coming.contains(n) && !failed.containsKey(n)) return n;
            return -1;
        }

        private void load() {
            while (true) {
                long number;
                synchronized (this) {
                    while (!closed && (number = next()) < 0) {
                        try { wait(); } catch (InterruptedException e) { return; }
                    }
                    if (closed) return;
                    number = next();
                    coming.add(number);
                }
                byte[] block = null;
                IOException why = null;
                int want = (int) Math.min(BLOCK, size - number * BLOCK);
                try {
                    block = parts.get(number * BLOCK, want);
                    if (block.length != want) throw new IOException("a part arrived short");
                } catch (IOException e) {
                    why = e;
                } catch (RuntimeException | OutOfMemoryError e) {
                    why = new IOException("a part could not be loaded", e);
                }
                synchronized (this) {
                    coming.remove(number);
                    if (closed) return;
                    if (why == null) {
                        kept.put(number, block);
                        paused = false;
                        failed.clear();
                        trim();
                    } else {
                        paused = true;
                        if (wanted.containsKey(number)) failed.put(number, why);
                    }
                    notifyAll();
                }
            }
        }

        /** Drops the longest unused blocks, never one ahead of the reader or one being waited for. */
        private void trim() {
            Iterator<Long> oldest = kept.keySet().iterator();
            int over = kept.size() - limit();
            while (over > 0 && oldest.hasNext()) {
                long n = oldest.next();
                if ((n >= cursor && n <= cursor + ahead) || wanted.containsKey(n)) continue;
                oldest.remove();
                over--;
            }
        }
    }
}
