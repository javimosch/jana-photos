package fr.intrane.mediabackup;

import android.content.Context;
import android.content.SharedPreferences;
import org.json.JSONArray;
import org.json.JSONException;
import org.json.JSONObject;
import java.io.File;
import java.io.IOException;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.Collections;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;

/** The chosen folders. The phone holds the official list; every change raises its revision. */
final class Folders {
    private static final int MAX_LISTED = 150, MAX_LIST_CHARS = 40000; // a reply must fit one 64 KB message

    static JSONArray list(Context c) {
        try { return new JSONArray(Config.prefs(c).getString("folders", "[]")); }
        catch (JSONException e) { return new JSONArray(); }
    }

    static List<String> paths(Context c) {
        List<String> out = new ArrayList<>();
        JSONArray a = list(c);
        for (int i = 0; i < a.length(); i++) out.add(a.optJSONObject(i).optString("path"));
        return out;
    }

    static int revision(Context c) { return Config.prefs(c).getInt("foldersRevision", 0); }

    /** The label prefix this phone owns, "" until the hub has told us who we are. */
    static String prefix(Context c) {
        String device = Config.prefs(c).getString("device", "");
        return device.isEmpty() ? "" : Core.prefix(device);
    }

    static String relative(File f) throws IOException {
        return f.getPath().substring(Config.storageRoot().getCanonicalPath().length() + 1);
    }

    /** A change made on the phone's own screen. Returns the paths that are newly selected. */
    static List<String> set(Context c, JSONArray in, int baseRevision) throws IOException, JSONException {
        synchronized (Once.class) { // the same lock as remote commands
            Map<String, Object> changes = new LinkedHashMap<>();
            List<String> added = stage(c, in, baseRevision, changes);
            if (!Config.store(c).commit(changes, Collections.<String>emptyList()))
                throw new IOException("could not save the folder list");
            return added;
        }
    }

    /**
     * Validates a replacement list, all or nothing, and puts it into changes. baseRevision
     * is the revision the editor was looking at: a newer change must not be overwritten.
     * The caller holds the Once lock and commits.
     */
    static List<String> stage(Context c, JSONArray in, int baseRevision, Map<String, Object> changes)
            throws IOException, JSONException {
        if (baseRevision != revision(c))
            throw new IOException("conflict: folders are at revision " + revision(c) + ", not " + baseRevision);
        List<String> paths = new ArrayList<>(), labels = new ArrayList<>(), before = new ArrayList<>(), added = new ArrayList<>();
        JSONArray old = list(c);
        for (int i = 0; i < old.length(); i++) before.add(old.getJSONObject(i).getString("path"));
        for (int i = 0; i < in.length(); i++) {
            JSONObject f = in.getJSONObject(i);
            paths.add(relative(Config.resolveFolder(f.getString("path"))));
            labels.add(f.getString("namespace"));
        }
        String problem = Core.folderProblem(paths, labels, prefix(c));
        if (problem != null) throw new IOException(problem);
        JSONArray out = new JSONArray();
        for (int i = 0; i < paths.size(); i++) {
            out.put(new JSONObject().put("path", paths.get(i)).put("namespace", labels.get(i)));
            if (!before.contains(paths.get(i))) added.add(paths.get(i));
        }
        // a folder that is no longer chosen loses its upload choice: adding it again starts empty
        Selection selection = Config.selection(c);
        if (selection.retain(paths)) Config.stage(selection, Config.selectionRevision(c), changes);
        changes.put("folders", out.toString());
        changes.put("foldersRevision", baseRevision + 1);
        return added;
    }

    /** Sub-folders that can be browsed or picked: no hidden ones, no symlinks. */
    static List<File> subfolders(File dir) throws IOException {
        File[] all = dir.listFiles();
        if (all == null) throw new IOException("cannot read folder (storage permission?)");
        Arrays.sort(all);
        List<File> out = new ArrayList<>();
        for (File f : all) if (!f.getName().startsWith(".") && f.isDirectory() && !isLink(f)) out.add(f);
        return out;
    }

    static boolean isLink(File f) throws IOException {
        return !f.getCanonicalPath().equals(new File(f.getParentFile().getCanonicalFile(), f.getName()).getPath());
    }

    /** {media, bytes} of the media files directly inside a folder. */
    static long[] count(File dir) {
        long[] n = {0, 0};
        File[] all = dir.listFiles();
        if (all != null)
            for (File f : all)
                if (!f.getName().startsWith(".") && Core.isMedia(f.getName()) && f.isFile()) { n[0]++; n[1] += f.length(); }
        return n;
    }

    /** Answer to list_dirs. Folder names and counts only, never file names. */
    static JSONObject browse(String path) throws IOException, JSONException {
        File root = Config.storageRoot().getCanonicalFile();
        File dir = path.isEmpty() ? root : Config.resolveFolder(path);
        JSONArray dirs = new JSONArray();
        int chars = 0;
        boolean truncated = false;
        for (File f : subfolders(dir)) {
            long[] n = count(f);
            JSONObject o = new JSONObject().put("path", relative(f)).put("media", n[0]).put("bytes", n[1]);
            chars += o.toString().length();
            if (dirs.length() == MAX_LISTED || chars > MAX_LIST_CHARS) { truncated = true; break; }
            dirs.put(o);
        }
        long[] own = count(dir);
        return new JSONObject().put("path", path.isEmpty() ? "" : relative(dir)).put("media", own[0]).put("bytes", own[1])
                .put("dirs", dirs).put("truncated", truncated);
    }
}
