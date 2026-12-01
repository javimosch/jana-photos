package fr.intrane.mediabackup;

import android.app.job.JobParameters;
import android.app.job.JobService;
import android.util.Log;

/** Every ~15 minutes: bring the service back if the system removed it, and sync. */
public class WatchdogJob extends JobService {
    @Override public boolean onStartJob(JobParameters p) {
        if (Config.enabled(this)) {
            try { BackupService.start(this, BackupService.START); }
            catch (RuntimeException e) { Log.w("MediaBackup", "watchdog could not start the service: " + e); }
        }
        return false;
    }
    @Override public boolean onStopJob(JobParameters p) { return false; }
}
