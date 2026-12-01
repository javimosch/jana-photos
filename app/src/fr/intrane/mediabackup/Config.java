package fr.intrane.mediabackup;

import android.content.Context;
import android.content.SharedPreferences;
import android.net.ConnectivityManager;
import android.net.Network;
import android.net.NetworkCapabilities;
import android.os.Environment;
import org.json.JSONArray;
import org.json.JSONException;
import org.json.JSONObject;
import java.io.File;
import java.io.IOException;
import java.net.URL;

/** Persisted settings, plus the two safety rules: which servers and which folders are allowed. */
final class Config {
    static SharedPreferences prefs(Context c) { return c.getSharedPreferences("config", Context.MODE_PRIVATE); }

    static String server(Context c) { return prefs(c).getString("server", ""); }
    static String token(Context c) { return prefs(c).getString("token", ""); }
    static String pin(Context c) { return prefs(c).getString("pin", ""); }
    static boolean uploads(Context c) { return prefs(c).getBoolean("uploads", false); }
    static int selectionRevision(Context c) { return prefs(c).getInt("selectionRevision", 0); }

    /** What to upload. Unreadable settings mean nothing, never everything. */
    static Selection selection(Context c) {
        try { return parseSelection(new JSONObject(prefs(c).getString("selection", "{}"))); }
        catch (JSONException | IllegalArgumentException e) { return new Selection(); }
    }

    /** {"path": ["*" | "yyyy" | "yyyy-MM", ...]} */
    static Selection parseSelection(JSONObject o) throws JSONException {
        java.util.Map<String, java.util.List<String>> in = new java.util.LinkedHashMap<>();
        for (java.util.Iterator<String> k = o.keys(); k.hasNext(); ) {
            String path = k.next();
            JSONArray a = o.getJSONArray(path);
            java.util.List<String> periods = new java.util.ArrayList<>();
            for (int i = 0; i < a.length(); i++) periods.add(a.getString(i));
            in.put(path, periods);
        }
        return Selection.of(in);
    }

    static JSONObject json(Selection s) throws JSONException {
        JSONObject o = new JSONObject();
        for (java.util.Map.Entry<String, java.util.List<String>> e : s.toMap().entrySet()) o.put(e.getKey(), new JSONArray(e.getValue()));
        return o;
    }

    static void stage(Selection s, int revision, java.util.Map<String, Object> changes) throws JSONException {
        changes.put("selection", json(s).toString());
        changes.put("selectionRevision", revision + 1);
    }

    /** A choice made on the phone's own screen, against the revision the screen showed. */
    static void saveSelection(Context c, Selection s, int baseRevision) throws IOException, JSONException {
        synchronized (Once.class) { // the same lock as remote commands
            if (selectionRevision(c) != baseRevision) throw new IOException("the selection was just changed: try again");
            java.util.Map<String, Object> changes = new java.util.LinkedHashMap<>();
            stage(s, baseRevision, changes);
            if (!store(c).commit(changes, java.util.Collections.<String>emptyList()))
                throw new IOException("could not save the selection");
        }
    }

    static boolean onMobile(Context c) {
        ConnectivityManager cm = c.getSystemService(ConnectivityManager.class);
        Network n = cm.getActiveNetwork();
        NetworkCapabilities caps = n == null ? null : cm.getNetworkCapabilities(n);
        return caps != null && caps.hasTransport(NetworkCapabilities.TRANSPORT_CELLULAR);
    }
    static boolean enabled(Context c) { return prefs(c).getBoolean("enabled", false); }
    static boolean paused(Context c) { return prefs(c).getBoolean("paused", false); }
    static boolean useWifi(Context c) { return prefs(c).getBoolean("wifi", true); }
    static boolean useMobile(Context c) { return prefs(c).getBoolean("mobile", true); }

    /** HTTPS only, including during development. */
    static URL checkedServer(String s) throws IOException {
        URL u = new URL(s.replaceAll("/+$", ""));
        if (!u.getProtocol().equals("https") || u.getHost().isEmpty()) throw new IOException("server must be https://");
        return u;
    }

    /** SHA-256 of the hub certificate as 64 hex digits, or "" to use the normal certificate checks. */
    static String checkedPin(String s) throws IOException {
        String p = s.replaceAll("[:\\s]", "").toLowerCase(java.util.Locale.ROOT);
        if (!p.isEmpty() && !p.matches("[0-9a-f]{64}")) throw new IOException("fingerprint must be 64 hex digits");
        return p;
    }

    /** The preferences as the all-or-nothing store commands are recorded in. */
    static Once.Store store(Context c) {
        SharedPreferences p = prefs(c);
        return new Once.Store() {
            @Override public String get(String key) { return p.getString(key, null); }
            @Override public boolean commit(java.util.Map<String, Object> puts, java.util.Collection<String> removes) {
                SharedPreferences.Editor e = p.edit();
                for (java.util.Map.Entry<String, Object> x : puts.entrySet()) {
                    Object v = x.getValue();
                    if (v instanceof Integer) e.putInt(x.getKey(), (Integer) v);
                    else if (v instanceof Boolean) e.putBoolean(x.getKey(), (Boolean) v);
                    else e.putString(x.getKey(), (String) v);
                }
                for (String k : removes) e.remove(k);
                return e.commit();
            }
        };
    }

    static boolean canReadFiles(Context c) {
        return Core.allFilesAccess(android.os.Build.VERSION.SDK_INT) ? Environment.isExternalStorageManager()
                : c.checkSelfPermission(android.Manifest.permission.READ_EXTERNAL_STORAGE) == android.content.pm.PackageManager.PERMISSION_GRANTED;
    }

    static File storageRoot() { return Environment.getExternalStorageDirectory(); }

    /** A folder the server may name: strictly inside shared storage, never the whole of it. */
    static File resolveFolder(String relative) throws IOException {
        File root = storageRoot().getCanonicalFile();
        File f = new File(root, relative).getCanonicalFile();
        if (!f.getPath().startsWith(root.getPath() + "/")) throw new IOException("folder outside shared storage: " + relative);
        return f;
    }

    /** Why talking to the hub about files is not allowed right now, or null when it is. */
    static String networkBlock(Context c) {
        ConnectivityManager cm = c.getSystemService(ConnectivityManager.class);
        Network n = cm.getActiveNetwork();
        NetworkCapabilities caps = n == null ? null : cm.getNetworkCapabilities(n);
        if (caps == null) return "no network";
        if (caps.hasTransport(NetworkCapabilities.TRANSPORT_CELLULAR)) return useMobile(c) ? null : "mobile data is switched off";
        return useWifi(c) ? null : "Wi-Fi is switched off";
    }
}
