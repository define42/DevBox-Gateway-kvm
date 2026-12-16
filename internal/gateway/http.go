package gateway

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"net"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/define42/DevBox-Gateway-kvm/internal/buildinfo"
)

//go:embed login.html security.html dashboard.html dashboard.js admin.html admin.js static
var webAssets embed.FS

type pageData struct {
	ApplicationVersion  string
	User, CSRF, Message string
	BaseImage, MemoryGB string
	Security            *securityView
	CPUs, MemoryMiB     int
	VMs                 []VM
	Admin               bool
	Images              []Image
	MaxImageUploadBytes int64
}

const ordinaryHTTPTimeout = 2 * time.Minute

// Apply the ordinary deadline only to routes that use it. Creation and VM
// actions need the original request context to honor longer configured waits.
func withRequestTimeout(timeout time.Duration, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), timeout)
		defer cancel()
		next(w, r.WithContext(ctx))
	}
}

func setHTTPWriteDeadline(controller *http.ResponseController, deadline time.Time) error {
	err := controller.SetWriteDeadline(deadline)
	if errors.Is(err, http.ErrNotSupported) {
		return nil
	}

	return err
}

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()
	handle := func(pattern string, f http.HandlerFunc) {
		mux.HandleFunc(pattern, withRequestTimeout(ordinaryHTTPTimeout, f))
	}
	handle("GET /{$}", s.dashboard)
	handle("GET /perf", s.perf)
	handle("GET /admin", s.adminPage)
	handle("GET /admin/diagnostics", s.adminDiagnostics)
	mux.HandleFunc("POST /admin/images", withRequestTimeout(s.uploadTimeout(), s.uploadImage))
	handle("POST /admin/images/{id}/delete", s.deleteImage)
	mux.HandleFunc("POST /admin/vms/{id}/{action}", s.adminVMAction)
	handle("GET /login", s.loginPage)
	if s.fido != nil {
		s.registerWebAuthn(mux)
		handle("GET /security", s.securityPage)
		handle("POST /security/{action}", s.securityAction)
	}
	handle("POST /logout", s.logout)
	mux.HandleFunc("POST /vms", s.createVM)
	mux.HandleFunc("POST /vms/{id}/{action}", s.vmAction)
	handle("GET /vms/{id}/performance", s.vmPerformance)
	handle("GET /static/{asset...}", serveWebAsset)
	handle("GET /health/latency", func(w http.ResponseWriter, r *http.Request) {
		if _, _, ok := s.requireSession(w, r); ok {
			w.WriteHeader(http.StatusNoContent)
		}
	})

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		if s.draining {
			s.mu.Unlock()
			http.Error(w, "Gateway is shutting down.", http.StatusServiceUnavailable)

			return
		}
		s.requests.Add(1)
		s.mu.Unlock()
		defer s.requests.Done()
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set(
			"Content-Security-Policy",
			"default-src 'none'; style-src 'self'; script-src 'self'; font-src 'self'; "+
				"img-src 'self' data:; connect-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'",
		)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		// no-referrer makes browser form POSTs send Origin: null, failing the origin guard below.
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("Strict-Transport-Security", "max-age=31536000")
		_, _, hasSession := s.requestSession(r)
		if !hasSession && s.httpConnectionAuthenticated(r) {
			// Even rejected requests cannot keep revoked/expired sessions'
			// authenticated capacity alive on the same socket.
			w.Header().Set("Connection", "close")
			r.Close = true
		}
		if !sameAuthority(r.Host, s.config.PublicAddress) {
			http.Error(w, "Unknown gateway address.", http.StatusMisdirectedRequest)

			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			origin, err := url.Parse(r.Header.Get("Origin"))
			if err != nil ||
				origin.Scheme != "https" ||
				origin.User != nil ||
				origin.Path != "" ||
				origin.RawQuery != "" ||
				origin.Fragment != "" ||
				!sameAuthority(
					origin.Host,
					s.config.PublicAddress,
				) {
				http.Error(w, "Please submit this form from the gateway page.", http.StatusForbidden)

				return
			}
		}
		// Validate a session before reading a potentially slow request body.
		// TLS, login-page cookies, and public assets never reserve authenticated capacity.
		if hasSession && !s.promoteHTTPConnection(r) {
			connectionBusy(w, r)

			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if r.URL.Path == "/auth/begin" || r.URL.Path == "/auth/finish" {
				r.Body = http.MaxBytesReader(w, r.Body, 128<<10)
				mux.ServeHTTP(w, r)

				return
			}
			if imageUploadRequest(r) {
				mux.ServeHTTP(w, r)

				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
			if err := r.ParseForm(); err != nil {
				http.Error(w, "Invalid form.", http.StatusBadRequest)

				return
			}
		}
		mux.ServeHTTP(w, r)
	})
}

// serveWebAsset exposes only the embedded frontend resources, never templates or host files.
func serveWebAsset(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("asset")
	var contentType string
	switch path.Ext(name) {
	case ".css":
		contentType = "text/css; charset=utf-8"
	case ".js":
		contentType = "text/javascript; charset=utf-8"
	case ".woff":
		contentType = "font/woff"
	case ".woff2":
		contentType = "font/woff2"
	default:
		http.NotFound(w, r)

		return
	}
	file := "static/" + name
	if name == "dashboard.js" || name == "admin.js" {
		file = name
	}
	data, err := webAssets.ReadFile(file)
	if err != nil {
		http.NotFound(w, r)

		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-cache")
	// #nosec G705 -- Immutable embedded CSS/JS/fonts, fixed MIME types, and nosniff; no reflected request content.
	_, _ = w.Write(data)
}

func sameAuthority(a, b string) bool {
	normalize := func(s string) string {
		host, port, err := net.SplitHostPort(s)
		if err != nil {
			if strings.Contains(s, ":") {
				return ""
			}
			host, port = s, "443"
		}

		return net.JoinHostPort(strings.ToLower(host), port)
	}

	return normalize(a) != "" && normalize(a) == normalize(b)
}

func (s *Server) render(w http.ResponseWriter, status int, file string, data pageData) {
	data.ApplicationVersion = buildinfo.Current().Version
	data.BaseImage = s.config.DesktopImage
	data.CPUs, data.MemoryMiB = s.config.DesktopCPUs, s.config.DesktopMemoryMiB
	if data.MemoryMiB > 0 {
		data.MemoryGB = strconv.FormatFloat(float64(data.MemoryMiB)/1024, 'f', -1, 64)
	}
	t, err := template.ParseFS(webAssets, file)
	if err != nil {
		http.Error(w, "Page unavailable.", http.StatusInternalServerError)

		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = t.Execute(w, data)
}

func (s *Server) loginPage(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.requestSession(r); ok {
		http.Redirect(w, r, "/", http.StatusSeeOther)

		return
	}
	s.render(w, http.StatusOK, "login.html", pageData{})
}

func (s *Server) completeLogin(w http.ResponseWriter, r *http.Request, account Account) error {
	if !account.Active() || r.Context().Err() != nil || !s.promoteHTTPConnection(r) {
		return ErrAuthentication
	}
	if key, _, ok := s.requestSession(r); ok {
		s.store.revoke(key)
	}
	raw, err := s.newLoginSession(account, clientIP(r.RemoteAddr))
	if err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: raw, Path: "/", Secure: true, HttpOnly: true,
		SameSite: http.SameSiteStrictMode, MaxAge: int(s.config.SessionTTL.Seconds()),
	})

	return nil
}

func equalToken(a, b string) bool {
	_, validA := tokenKey(a)
	_, validB := tokenKey(b)

	return validA && validB && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func (s *Server) requestSession(r *http.Request) ([sha256.Size]byte, browserSession, bool) {
	cookie, err := r.Cookie(sessionCookie)
	if err != nil {
		return [sha256.Size]byte{}, browserSession{}, false
	}

	key, sess, ok := s.store.session(cookie.Value, clientIP(r.RemoteAddr))
	if ok && s.config.Accounts != nil && !s.config.Accounts.current(r.Context(), sess) {
		if r.Context().Err() == nil {
			s.store.revoke(key)
		}

		return key, browserSession{}, false
	}

	return key, sess, ok
}

func (s *Server) requireSession(w http.ResponseWriter, r *http.Request) ([sha256.Size]byte, browserSession, bool) {
	key, sess, ok := s.requestSession(r)
	if !ok {
		http.Redirect(w, r, "/login", http.StatusSeeOther)

		return key, sess, false
	}
	if r.Method == http.MethodPost && !equalToken(sess.csrf, r.PostForm.Get("csrf")) {
		http.Error(w, "Reload the page and try again.", http.StatusForbidden)

		return key, sess, false
	}

	return key, sess, true
}

func (s *Server) dashboard(w http.ResponseWriter, r *http.Request) {
	_, sess, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	data, err := s.dashboardData(r, sess)
	status := http.StatusOK
	if err != nil {
		status, data.Message = backendError(err)
	}
	s.render(w, status, "dashboard.html", data)
}

func (s *Server) dashboardData(r *http.Request, sess browserSession) (pageData, error) {
	data := pageData{User: sess.owner, CSRF: sess.csrf, Admin: sess.IsAdmin}
	vms, err := s.config.Backend.List(r.Context(), sess.owner)
	if err != nil {
		return data, err
	}
	for _, vm := range vms {
		if vm.Owner == sess.owner {
			data.VMs = append(data.VMs, vm)
		}
	}
	if images, supported := s.config.Backend.(ImageBackend); supported {
		data.Images, err = images.Images(r.Context())
	}

	return data, err
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	key, sess, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	s.store.revoke(key)
	s.audit.record(auditEvent{
		Event: "session.logout", Outcome: "success", Actor: sess.subject, Peer: clientIP(r.RemoteAddr),
	})
	http.SetCookie(
		w,
		&http.Cookie{
			Name:     sessionCookie,
			Path:     "/",
			Secure:   true,
			HttpOnly: true,
			SameSite: http.SameSiteStrictMode,
			MaxAge:   -1,
		},
	)
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func (s *Server) createVM(w http.ResponseWriter, r *http.Request) {
	password := takeFormSecret(r, "guest_password")
	confirm := takeFormSecret(r, "guest_password_confirm")
	key, sess, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	name := strings.TrimSpace(r.PostForm.Get("name"))
	if name == "" || len(name) > 63 {
		http.Error(
			w,
			"Choose a desktop name using 1–63 lowercase letters, numbers, or hyphens.",
			http.StatusBadRequest,
		)

		return
	}
	hash, access, ok := s.creationPasswordHash(w, r, key, sess, password, confirm)
	if !ok {
		return
	}
	imageID := r.PostForm.Get("image")
	ctx, cancel, err := s.creationContext(r.Context(), w)
	if err != nil {
		http.Error(w, "Cannot start desktop creation.", http.StatusInternalServerError)

		return
	}
	defer cancel()
	backend, supported := s.config.Backend.(CreationProgressBackend)
	if s.config.Accounts != nil {
		manager, ok := s.config.Backend.(*Manager)
		if !ok || manager.config.Accounts != s.config.Accounts {
			http.Error(w, "Desktop provisioning unavailable.", http.StatusServiceUnavailable)

			return
		}
		backend = accountCreator{manager, access}
		supported = true
	}
	if supported && r.Header.Get("Accept") == creationProgressMediaType {
		s.streamCreation(ctx, w, sess.owner, name, hash, imageID, backend)

		return
	}

	if s.config.Accounts != nil {
		_, err = backend.CreateWithProgress(ctx, sess.owner, name, hash, imageID, nil)
	} else if images, supported := s.config.Backend.(ImageBackend); supported {
		_, err = images.CreateWithImage(ctx, sess.owner, name, hash, imageID)
	} else if imageID != "" {
		err = ErrInvalid
	} else {
		_, err = s.config.Backend.Create(ctx, sess.owner, name, hash)
	}
	if err != nil {
		status, message := backendError(err)
		if errors.Is(err, ErrNotFound) {
			message = "That base image is no longer available. Choose another image."
		}
		data, _ := s.dashboardData(r.WithContext(ctx), sess)
		data.Message = message
		s.render(w, status, "dashboard.html", data)

		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) ownedVM(r *http.Request, owner, id string) (VM, error) {
	vms, err := s.config.Backend.List(r.Context(), owner)
	if err != nil {
		return VM{}, err
	}
	for _, vm := range vms {
		if vm.ID == id && vm.Owner == owner {
			return vm, nil
		}
	}

	return VM{}, ErrNotFound
}

// Check eligibility before prompting. The actual delete rechecks access and
// the manager checks the stopped state under the VM lock.
func (s *Server) checkDeletionTarget(r *http.Request, sess browserSession, id string) error {
	var vm VM
	var err error
	if backend, ok := s.config.Backend.(AdminBackend); ok && sess.IsAdmin {
		vm, err = backend.GetAny(r.Context(), id)
	} else {
		vm, err = s.ownedVM(r, sess.owner, id)
	}
	if err != nil {
		return err
	}
	if vm.ID != id {
		return ErrNotFound
	}
	if vm.State != "stopped" {
		return ErrConflict
	}

	return nil
}

var errDeleteVerification = errors.New("passkey verification required for desktop deletion")

// Both dashboards consume the proof before attempting deletion, even when
// the VM changed state while the user was verifying their passkey.
func (s *Server) deleteVM(ctx context.Context, r *http.Request, vm VM) error {
	if !s.consumeVerification(r, verificationScope{Purpose: deleteVMPurpose, VM: vm.ID}) {
		return errDeleteVerification
	}
	if vm.State != "stopped" {
		return ErrConflict
	}

	return s.config.Backend.Delete(ctx, vm.Owner, vm.ID)
}

// changePower runs only after the dashboard has checked access to the VM.
// Allow the normal HTTP budget for queueing, cleanup and responding in addition
// to the manager's readiness or graceful shutdown wait. Alternate backends get
// an ordinary operation budget. An earlier client deadline always wins.
func (s *Server) changePower(w http.ResponseWriter, r *http.Request, vm VM) error {
	start := r.PathValue("action") == "start"
	wait := ordinaryHTTPTimeout
	if manager, ok := s.config.Backend.(*Manager); ok {
		wait = manager.config.StopTimeout
		if start {
			wait = manager.config.StartTimeout
		}
	}
	ctx, cancel := context.WithDeadline(r.Context(), time.Now().Add(ordinaryHTTPTimeout).Add(wait))
	defer cancel()
	deadline, _ := ctx.Deadline()
	if err := setHTTPWriteDeadline(http.NewResponseController(w), deadline); err != nil {
		return err
	}
	if start {
		return s.config.Backend.Start(ctx, vm.Owner, vm.ID)
	}

	return s.config.Backend.Stop(ctx, vm.Owner, vm.ID)
}

func (s *Server) vmAction(w http.ResponseWriter, r *http.Request) {
	key, sess, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), ordinaryHTTPTimeout)
	defer cancel()
	vm, err := s.ownedVM(r.WithContext(ctx), sess.owner, r.PathValue("id"))
	if err != nil {
		status, message := backendError(err)
		http.Error(w, message, status)

		return
	}
	switch r.PathValue("action") {
	case "start", "stop":
		err = s.changePower(w, r, vm)
	case "delete":
		err = s.deleteVM(ctx, r, vm)
	case "rdp":
		s.downloadRDP(w, r.WithContext(ctx), key, sess, vm)

		return
	default:
		http.NotFound(w, r)

		return
	}
	if err != nil {
		status, message := backendError(err)
		http.Error(w, message, status)

		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) downloadRDP(
	w http.ResponseWriter,
	r *http.Request,
	key [sha256.Size]byte,
	sess browserSession,
	vm VM,
) {
	if _, err := s.config.Backend.RDP(r.Context(), sess.owner, vm.ID); err != nil {
		status, message := backendError(err)
		http.Error(w, message, status)

		return
	}
	token, err := s.store.grant(key, vm.ID)
	if err != nil {
		http.Error(w, "Sign in again to connect.", http.StatusUnauthorized)

		return
	}
	w.Header().Set("Content-Type", "application/x-rdp")
	w.Header().Set("Content-Disposition", `attachment; filename="desktop.rdp"`)
	_, _ = fmt.Fprintf(
		w, "full address:s:%s\r\nusername:s:%s\r\nloadbalanceinfo:s:%s\r\n"+
			"screen mode id:i:2\r\nuse multimon:i:0\r\nsession bpp:i:32\r\nauthentication level:i:1\r\n"+
			"enablecredsspsupport:i:1\r\nnegotiate security layer:i:1\r\nprompt for credentials:i:1\r\n"+
			"prompt for credentials on client:i:1\r\n"+
			"autoreconnection enabled:i:0\r\nredirectclipboard:i:0\r\n"+
			"audiomode:i:0\r\naudiocapturemode:i:0\r\n",
		s.config.PublicAddress, sess.owner, token,
	)
}
