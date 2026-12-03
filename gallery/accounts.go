package gallery

// Accounts and phone setup. Everyone signed in sees the whole library; accounts say
// who may connect phones and whose each camera or phone model is. Only the
// administrator (-admin) adds accounts and changes those links. Nothing here removes
// an account or a phone.
//
// These routes exist only behind a real session (see Auth.Wrap): the loopback
// shortcut that skips sign-in never reaches them.

import (
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"
	"rsc.io/qr"
)

//go:embed portal.html
var portalPage []byte

const apkURL = "/download/jana-backups.apk"

var accountIDRe = regexp.MustCompile(`^[a-z][a-z0-9]{0,15}$`) // no dash: it separates account from phone

// Account is what the auth file records beside a password.
type Account struct {
	Name       string `json:"name"`
	MustChange bool   `json:"mustChange,omitempty"` // still on the password the admin saw
}

// Portal is the account and phone-setup part of the gallery.
type Portal struct {
	Admin     string
	HubSocket string // the hub's -enrol-socket; "" disables phone setup
	APK       string // the app file to offer; "" hides the download
	Models    func() ([]CaptureModel, error)
}

type CaptureModel struct {
	Model string `json:"model"`
	Label string `json:"label"`
	Type  string `json:"type"`
	Owner string `json:"owner"` // "" means not assigned
	Fixed bool   `json:"fixed"` // not a phone: always the administrator's
}

// owners fills in who each model belongs to.
func owners(models []CaptureModel, chosen map[string]string, admin string, users map[string]string) []CaptureModel {
	for i := range models {
		m := &models[i]
		if m.Type != "phone" {
			m.Owner, m.Fixed = admin, true
		} else if o := chosen[m.Model]; users[o] != "" {
			m.Owner = o
		}
	}
	return models
}

func (d *DB) CaptureModels() ([]CaptureModel, error) {
	out := []CaptureModel{}
	if !d.hasDevices {
		return out, nil
	}
	rows, err := d.conn.Query("SELECT model, COALESCE(label, model), COALESCE(type, 'other') FROM devices ORDER BY type = 'phone' DESC, 2")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var m CaptureModel
		if err := rows.Scan(&m.Model, &m.Label, &m.Type); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// updateAuthFile applies a change to the file as it is now on disk (so a password
// set from the command line meanwhile is not lost) and replaces it atomically.
func updateAuthFile(path string, change func(*authFile) error) (*authFile, error) {
	f, err := readAuthFile(path)
	if err != nil {
		return nil, err
	}
	if f.Accounts == nil {
		f.Accounts = map[string]*Account{}
	}
	if err := change(f); err != nil {
		return nil, err
	}
	return f, writeAuthFile(path, f)
}

// change runs update and adopts the result.
func (a *Auth) change(update func(*authFile) error) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	f, err := updateAuthFile(a.path, update)
	if err != nil {
		return err
	}
	a.users, a.accounts, a.modelOwners, a.revoked = f.Users, f.Accounts, f.ModelOwners, f.Revoked
	return nil
}

func (a *Auth) user(name string) (hash string, account Account) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if acc := a.accounts[name]; acc != nil {
		account = *acc
	}
	if account.Name == "" {
		account.Name = strings.ToUpper(name)
	}
	return a.users[name], account
}

// firstPassword is easy to read out and type, and about 59 bits strong.
func firstPassword() (string, error) {
	const letters = "abcdefghjkmnpqrstuvwxyz23456789"
	var s strings.Builder
	for i := 0; i < 12; i++ {
		if i > 0 && i%4 == 0 {
			s.WriteByte('-')
		}
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(letters))))
		if err != nil {
			return "", err
		}
		s.WriteByte(letters[n.Int64()])
	}
	return s.String(), nil
}

func validName(s string) bool {
	if s == "" || s != strings.TrimSpace(s) || utf8.RuneCountInString(s) > 30 {
		return false
	}
	for _, r := range s {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != ' ' && r != '-' && r != '\'' {
			return false
		}
	}
	return true
}

var errTaken = errors.New("that ID is already used")

// createAccount returns the first password, which is stored only as a hash.
func (a *Auth) createAccount(id, name string) (string, error) {
	if !accountIDRe.MatchString(id) {
		return "", errors.New("ID: start with a letter; lowercase letters and digits only, no dash")
	}
	if !validName(name) {
		return "", errors.New("a name of up to 30 letters is needed")
	}
	password, err := firstPassword()
	if err != nil {
		return "", err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return "", err
	}
	return password, a.change(func(f *authFile) error {
		if f.Users[id] != "" || f.Accounts[id] != nil {
			return errTaken
		}
		f.Users[id] = string(hash)
		f.Accounts[id] = &Account{Name: name, MustChange: true}
		return nil
	})
}

// cameraOwners is a copy of which account each camera model belongs to.
func (a *Auth) cameraOwners() map[string]string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	out := map[string]string{}
	for model, owner := range a.modelOwners {
		out[model] = owner
	}
	return out
}

// portalHeaders: the pages run only their own inline script and talk only to us.
func portalHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'")
}

// readPost accepts only a same-site JSON POST: another site cannot send one.
func readPost(w http.ResponseWriter, r *http.Request, into any) bool {
	if r.Method != http.MethodPost || !sameOrigin(r) || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		authError(w, http.StatusForbidden, "request refused")
		return false
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(into) != nil {
		authError(w, http.StatusBadRequest, "bad request")
		return false
	}
	return true
}

// serveAccount answers the account routes for a signed-in user. It returns false
// for anything else.
func (a *Auth) serveAccount(w http.ResponseWriter, r *http.Request, user string) bool {
	p := a.portal
	_, account := a.user(user)
	admin := p != nil && user == p.Admin
	get := r.Method == http.MethodGet || r.Method == http.MethodHead
	path := r.URL.Path
	switch {
	case path == "/auth/me":
		authJSON(w, http.StatusOK, map[string]any{"user": user, "name": account.Name, "admin": admin,
			"mustChange": account.MustChange, "portal": p != nil})
		return true
	case path == "/auth/logout":
		return false
	case path == "/auth/password":
		a.changePassword(w, r, user)
		return true
	case path == "/account" && get:
		portalHeaders(w)
		w.Write(portalPage)
		return true
	case account.MustChange:
		// until the password the admin saw is replaced, nothing else is open
		if get && (path == "/" || p != nil && (path == "/setup" || path == "/accounts")) {
			w.Header().Set("Cache-Control", "no-store")
			http.Redirect(w, r, "/account", http.StatusSeeOther)
		} else {
			authError(w, http.StatusForbidden, "change your first password")
		}
		return true
	case p == nil:
		return false
	case (path == "/setup" || path == "/accounts") && get:
		if path == "/accounts" && !admin {
			authError(w, http.StatusForbidden, "only the administrator")
			return true
		}
		portalHeaders(w)
		w.Write(portalPage)
		return true
	case path == "/api/setup/info" && get:
		out := map[string]any{"phoneSetup": p.HubSocket != "", "apk": nil}
		if st, err := os.Stat(p.APK); p.APK != "" && err == nil && st.Mode().IsRegular() {
			out["apk"] = map[string]any{"url": apkURL, "bytes": st.Size(), "updated": st.ModTime().Unix()}
		}
		authJSON(w, http.StatusOK, out)
		return true
	case path == apkURL && get:
		f, err := os.Open(p.APK)
		if p.APK == "" || err != nil {
			authError(w, http.StatusNotFound, "the app is not available here")
			return true
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil || !st.Mode().IsRegular() {
			authError(w, http.StatusNotFound, "the app is not available here")
			return true
		}
		w.Header().Set("Content-Type", "application/vnd.android.package-archive")
		w.Header().Set("Content-Disposition", `attachment; filename="jana-backups.apk"`)
		w.Header().Set("Cache-Control", "no-store")
		http.ServeContent(w, r, "", st.ModTime(), f)
		return true
	case path == "/api/setup/code" && !get:
		var in struct{}
		if readPost(w, r, &in) {
			p.issueCode(w, r, user) // the account is the session's, never the request's
		}
		return true
	case strings.HasPrefix(path, "/api/setup/code/") && get:
		id := strings.TrimPrefix(path, "/api/setup/code/")
		if !regexp.MustCompile(`^[0-9a-f]{16}$`).MatchString(id) {
			authError(w, http.StatusNotFound, "no such code")
			return true
		}
		p.relay(w, r.Context(), "/accounts/"+url.PathEscape(user)+"/codes/"+id)
		return true
	case path == "/api/setup/phones" && get:
		p.relay(w, r.Context(), "/accounts/"+url.PathEscape(user)+"/phones")
		return true
	case path == "/api/accounts" || path == "/api/accounts/models":
		if !admin {
			authError(w, http.StatusForbidden, "only the administrator")
		} else if path == "/api/accounts/models" {
			a.setModelOwner(w, r)
		} else if get {
			a.listAccounts(w, r)
		} else {
			var in struct{ ID, Name string }
			if !readPost(w, r, &in) {
				return true
			}
			password, err := a.createAccount(in.ID, in.Name)
			if err != nil {
				code := http.StatusBadRequest
				if errors.Is(err, errTaken) {
					code = http.StatusConflict
				}
				authError(w, code, err.Error())
				return true
			}
			logf("accounts: %q created %q", user, in.ID)
			authJSON(w, http.StatusOK, map[string]string{"id": in.ID, "password": password})
		}
		return true
	}
	return false
}

func (a *Auth) changePassword(w http.ResponseWriter, r *http.Request, user string) {
	var in struct{ Current, New string }
	if !readPost(w, r, &in) {
		return
	}
	// a borrowed session must not be able to guess the password
	if ok, _ := a.limiter.allow(a.clientIP(r), time.Now()); !ok {
		authError(w, http.StatusTooManyRequests, "too many attempts: wait a minute")
		return
	}
	hash, _ := a.user(user)
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(in.Current)) != nil {
		authError(w, http.StatusForbidden, "the current password is wrong")
		return
	}
	if len(in.New) < minPassword || len(in.New) > 72 || in.New == in.Current {
		authError(w, http.StatusBadRequest, "choose a different password of at least 10 characters")
		return
	}
	next, err := bcrypt.GenerateFromPassword([]byte(in.New), bcrypt.DefaultCost)
	if err == nil {
		err = a.change(func(f *authFile) error {
			if f.Users[user] != hash {
				return errors.New("the password was just changed elsewhere")
			}
			f.Users[user] = string(next)
			if f.Accounts[user] == nil {
				f.Accounts[user] = &Account{Name: strings.ToUpper(user)}
			}
			f.Accounts[user].MustChange = false
			return nil
		})
	}
	if err != nil {
		logf("accounts: password change for %q: %v", user, err)
		authError(w, http.StatusInternalServerError, "could not save the new password")
		return
	}
	logf("accounts: %q changed their password", user)
	setCookie(w, r, a.token(user, time.Now().Add(sessionTTL)), int(sessionTTL/time.Second))
	authJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (a *Auth) models() ([]CaptureModel, error) {
	if a.portal.Models == nil {
		return []CaptureModel{}, nil
	}
	models, err := a.portal.Models()
	if err != nil {
		return nil, err
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return owners(models, a.modelOwners, a.portal.Admin, a.users), nil
}

func (a *Auth) listAccounts(w http.ResponseWriter, r *http.Request) {
	models, err := a.models()
	if err != nil {
		logf("accounts: models: %v", err)
		authError(w, http.StatusInternalServerError, "cannot read the device list")
		return
	}
	a.mu.RLock()
	ids := make([]string, 0, len(a.users))
	for id := range a.users {
		ids = append(ids, id)
	}
	a.mu.RUnlock()
	sort.Strings(ids)
	list := []map[string]any{}
	for _, id := range ids {
		_, acc := a.user(id)
		entry := map[string]any{"id": id, "name": acc.Name, "admin": id == a.portal.Admin, "mustChange": acc.MustChange, "phones": nil}
		// null means unknown (setup off or hub away), never "no phones"
		if status, body, err := a.portal.hub(r.Context(), http.MethodGet, "/accounts/"+url.PathEscape(id)+"/phones"); err == nil && status == 200 {
			entry["phones"] = json.RawMessage(body)
		}
		list = append(list, entry)
	}
	authJSON(w, http.StatusOK, map[string]any{"accounts": list, "models": models})
}

func (a *Auth) setModelOwner(w http.ResponseWriter, r *http.Request) {
	var in struct{ Model, Owner string }
	if !readPost(w, r, &in) {
		return
	}
	models, err := a.models()
	if err != nil {
		authError(w, http.StatusInternalServerError, "cannot read the device list")
		return
	}
	var found *CaptureModel
	for i := range models {
		if models[i].Model == in.Model {
			found = &models[i]
		}
	}
	if found == nil || found.Fixed {
		authError(w, http.StatusBadRequest, "only a known phone model can be assigned; other devices belong to the administrator")
		return
	}
	err = a.change(func(f *authFile) error {
		if in.Owner != "" && f.Users[in.Owner] == "" {
			return errors.New("no such account")
		}
		if f.ModelOwners == nil {
			f.ModelOwners = map[string]string{}
		}
		if in.Owner == "" {
			delete(f.ModelOwners, in.Model)
		} else {
			f.ModelOwners[in.Model] = in.Owner
		}
		return nil
	})
	if err != nil {
		authError(w, http.StatusBadRequest, err.Error())
		return
	}
	authJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// hub talks to the hub's setup socket, which offers codes and phone lists only.
func (p *Portal) hub(ctx context.Context, method, path string) (int, []byte, error) {
	if p.HubSocket == "" {
		return 0, nil, errors.New("phone setup is not configured")
	}
	c := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", p.HubSocket)
		}}}
	req, err := http.NewRequestWithContext(ctx, method, "http://hub"+path, nil)
	if err != nil {
		return 0, nil, err
	}
	res, err := c.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	return res.StatusCode, body, err
}

func (p *Portal) relay(w http.ResponseWriter, ctx context.Context, path string) {
	status, body, err := p.hub(ctx, http.MethodGet, path)
	if err != nil || !json.Valid(body) {
		authError(w, http.StatusBadGateway, "the backup server cannot be reached")
		return
	}
	authJSON(w, status, json.RawMessage(body))
}

func (p *Portal) issueCode(w http.ResponseWriter, r *http.Request, user string) {
	status, body, err := p.hub(r.Context(), http.MethodPost, "/accounts/"+url.PathEscape(user)+"/codes")
	var out struct {
		ID, Link, Error string
		ExpiresAt       int64
	}
	if err == nil {
		err = json.Unmarshal(body, &out)
	}
	if err != nil || (status == 200 && (out.ID == "" || !strings.HasPrefix(out.Link, "janabackups://setup?"))) {
		logf("accounts: setup code for %q: %v", user, err)
		authError(w, http.StatusBadGateway, "the backup server cannot be reached")
		return
	}
	if status != 200 {
		authError(w, status, out.Error)
		return
	}
	code, err := qr.Encode(out.Link, qr.M)
	if err != nil {
		authError(w, http.StatusInternalServerError, "cannot draw the setup code")
		return
	}
	pin := ""
	if u, err := url.Parse(out.Link); err == nil && len(u.Query().Get("pin")) == 64 {
		pin = u.Query().Get("pin")[56:60] + " " + u.Query().Get("pin")[60:]
	}
	logf("accounts: setup code made for %q", user) // never the code itself
	authJSON(w, http.StatusOK, map[string]any{"id": out.ID, "link": out.Link, "expiresAt": out.ExpiresAt, "now": time.Now().Unix(),
		"pinEnd": pin, "qr": "data:image/png;base64," + base64.StdEncoding.EncodeToString(code.PNG())})
}

// handleAccountsImport sets names and phone-model owners from a draft file. It
// creates no account and touches no password.
func handleAccountsImport(args []string, out io.Writer) error {
	if len(args) != 2 {
		return errors.New("usage: jana-photos accounts-import AUTH_FILE DRAFT.json")
	}
	data, err := os.ReadFile(args[1])
	if err != nil {
		return err
	}
	var draft struct {
		Accounts []struct {
			ID, Name       string
			CaptureDevices []string
		}
	}
	if err := json.Unmarshal(data, &draft); err != nil {
		return err
	}
	_, err = updateAuthFile(args[0], func(f *authFile) error {
		if f.ModelOwners == nil {
			f.ModelOwners = map[string]string{}
		}
		for _, a := range draft.Accounts {
			if f.Users[a.ID] == "" {
				fmt.Fprintf(out, "skipped %q: no sign-in with that name\n", a.ID)
				continue
			}
			if f.Accounts[a.ID] == nil {
				f.Accounts[a.ID] = &Account{}
			}
			if validName(a.Name) {
				f.Accounts[a.ID].Name = a.Name
			}
			for _, m := range a.CaptureDevices {
				f.ModelOwners[m] = a.ID // ignored for anything that is not a phone
			}
			fmt.Fprintf(out, "%s: %d models\n", a.ID, len(a.CaptureDevices))
		}
		return nil
	})
	return err
}
