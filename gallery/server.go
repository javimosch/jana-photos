package gallery

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

//go:embed ui/*
var uiFiles embed.FS

var (
	serverInstance *http.Server
	serverMu       sync.Mutex
)

type ServerConfig struct {
	Port      int
	Addr      string // listen address; "" = every address on Port
	MediaRoot string
	DBPath    string
	ThumbDir  string
	AuthUser  string
	AuthPass  string
	MaxConcurrent int
	FacesDB   string
	HDSince   string
	Groups    string
	EditsDB   string
	AuthFile       string
	LocalSignIn    bool // with AuthFile: ask this machine's own connections to sign in too
	TrustedProxies string
	ReplicaFrom    string
	HDFolders string
	Admin          string
	HubEnrolSocket string
	APK            string
	HideSmall      bool // the web gallery hides small images until asked for them
	TrimNames      string // comma-separated pieces left out of folder labels
	AppSocket      string // view-only API for the phone app, for the hub
	AppGroup       string
}

type StatusResponse struct {
	Status    string    `json:"status"`
	Port      int       `json:"port"`
	Uptime    string    `json:"uptime"`
	Version   string    `json:"version"`
	StartTime time.Time `json:"start_time"`
	MediaRoot string    `json:"media_root"`
	HideSmall bool      `json:"hide_small"`
	TrimNames []string  `json:"trim_folder_names"`
	Files     int       `json:"files_indexed"`
}

var serverStatus StatusResponse

func startServer(cfg ServerConfig) {
	db, err := OpenDB(cfg.DBPath)
	if err != nil {
		log.Fatalf("Failed to open database: %v", err)
	}
	defer db.Close()

	thumbs := NewThumbCache(cfg.ThumbDir)

	// Face recognition (opt-in: only if faces-db flag is set and file exists)
	var faceHandler *FaceHandler
	var faceDB *FaceDB
	if cfg.FacesDB != "" {
		if fdb, err := OpenFaceDB(cfg.FacesDB); err == nil {
			faceDB = fdb
			faceHandler = NewFaceHandler(fdb, cfg.MediaRoot)
			log.Printf("Face recognition: enabled (%s)", cfg.FacesDB)
		} else {
			log.Printf("Face recognition: disabled (%v)", err)
		}
	}

	gallery := NewGalleryHandler(db, thumbs, cfg.MediaRoot, faceDB)
	if cfg.EditsDB != "" {
		edits, err := OpenEditsDB(cfg.EditsDB)
		if err != nil {
			log.Fatalf("Failed to open edits database: %v", err)
		}
		defer edits.Close()
		gallery.edits = edits
		// before anything is served: what is in Trash must never show, not even at start
		if err := gallery.RefreshTrash(); err != nil {
			log.Fatalf("Failed to read Trash: %v", err)
		}
		gallery.KeepTrashApplied(time.Minute)
	}
	// refresh the "missing from primary" set at startup + every 10 minutes
	gallery.StartSourceRefresh(10 * time.Minute)

	mux := http.NewServeMux()

	// API endpoints
	gallery.RegisterRoutes(mux)
	mux.HandleFunc("/api/status", handleStatusAPI)
	mux.HandleFunc("/api/health", handleHealthAPI)

	// Face recognition routes
	if faceHandler != nil {
		faceHandler.RegisterRoutes(mux)
	}

	// Static UI
	uiSub, _ := fs.Sub(uiFiles, "ui")
	fileServer := http.FileServer(http.FS(uiSub))
	mux.Handle("/", fileServer)

	// middleware chain
	logging := LoggingMiddleware()
	if cfg.AuthFile != "" {
		logging = func(next http.Handler) http.Handler { return next }
	}
	handler := Chain(gallery.WithVisibility(mux),
		logging,
		AuthMiddleware(cfg.AuthUser, cfg.AuthPass),
		NewRateLimiter(cfg.MaxConcurrent).Middleware(),
		CacheMiddleware(3600),
	)

	// Sign-in goes outermost. A bad auth file stops the server: never run open.
	if cfg.AuthFile != "" {
		auth, err := NewAuth(cfg.AuthFile, cfg.TrustedProxies, cfg.ReplicaFrom)
		if err != nil {
			log.Fatalf("Sign-in setup failed: %v", err)
		}
		// without this, a proxy on this machine that adds no forwarding header lets anyone in
		auth.localSignIn = cfg.LocalSignIn
		if cfg.Admin != "" {
			if hash, _ := auth.user(cfg.Admin); hash == "" {
				log.Fatalf("-admin %q is not a user in the auth file", cfg.Admin)
			}
			auth.portal = &Portal{Admin: cfg.Admin, HubSocket: cfg.HubEnrolSocket, APK: cfg.APK, Models: db.CaptureModels}
			log.Printf("Accounts: administrator %q, phone setup %v, app download %v", cfg.Admin, cfg.HubEnrolSocket != "", cfg.APK != "")
		}
		if cfg.AppSocket != "" {
			l, err := listenApp(cfg.AppSocket, cfg.AppGroup)
			if err != nil {
				// the web gallery must not go down because the app's socket cannot be made
				log.Printf("App access: disabled (%v)", err)
			} else {
				go func() { log.Printf("App access stopped: %v", gallery.serveApp(l, auth)) }()
				log.Printf("App access: view only, on %s", cfg.AppSocket)
			}
		}
		handler = LoggingMiddleware()(auth.Wrap(handler))
		log.Printf("Sign-in: required (%d users)", len(auth.users))
	}

	serverStatus = StatusResponse{
		Status:    "running",
		Port:      cfg.Port,
		Version:   Version,
		StartTime: time.Now(),
		MediaRoot: cfg.MediaRoot,
		HideSmall: cfg.HideSmall,
		TrimNames: splitNames(cfg.TrimNames),
	}

	count, _ := db.UniqueSHA256Count()
	serverStatus.Files = count

	serverInstance = &http.Server{
		Addr:         listenAddr(cfg),
		Handler:      handler,
		ReadTimeout:  30 * time.Second,
		WriteTimeout: 300 * time.Second, // long for video streaming
		IdleTimeout:  120 * time.Second,
	}

	log.Printf("Media Gallery starting on :%d", cfg.Port)
	log.Printf("Media root: %s", cfg.MediaRoot)
	log.Printf("Database: %s", cfg.DBPath)
	log.Printf("Thumbnails: %s", cfg.ThumbDir)
	log.Printf("Files indexed: %d", count)

	if err := serverInstance.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatalf("Server error: %v", err)
	}
}

func splitNames(list string) []string {
	out := []string{}
	for _, p := range strings.Split(list, ",") {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func listenAddr(cfg ServerConfig) string {
	if cfg.Addr != "" {
		return cfg.Addr
	}
	return fmt.Sprintf(":%d", cfg.Port)
}

func handleStatusAPI(w http.ResponseWriter, r *http.Request) {
	serverMu.Lock()
	serverStatus.Uptime = time.Since(serverStatus.StartTime).String()
	serverMu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(serverStatus)
}

func handleHealthAPI(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{
		"status":  "healthy",
		"version": Version,
	})
}

// resolvePath safely joins mediaRoot with relpath, preventing directory traversal
func resolvePath(mediaRoot, relpath string) (string, bool) {
	clean := filepath.Clean("/" + relpath)
	if strings.Contains(clean, "..") {
		return "", false
	}
	full := filepath.Join(mediaRoot, clean)
	absRoot, _ := filepath.Abs(mediaRoot)
	absFull, _ := filepath.Abs(full)
	if !strings.HasPrefix(absFull, absRoot) {
		return "", false
	}
	return full, true
}

func init() {
	// suppress embed errors at init
	_ = os.Stderr
}
