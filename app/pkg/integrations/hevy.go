package integrations

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/adriein/soma/app/internal/workout"
	"github.com/adriein/soma/app/pkg/constants"
	"github.com/mxschmitt/playwright-go"
	"github.com/rotisserie/eris"
)

const (
	HevyExportURL = "https://hevy.com/settings?export"
	HevyLoginURL  = "https://hevy.com/login"

	defaultHevyTimeout = 45 * time.Second
)

type HevyConfig struct {
	ProfileDir string
	ExportURL  string
	LoginURL   string
	Timeout    time.Duration
}

func DefaultHevyConfig() HevyConfig {
	profileDir := os.Getenv(constants.HevyProfileDir)
	if profileDir == "" {
		configDir, err := os.UserConfigDir()
		if err != nil || configDir == "" {
			configDir = os.TempDir()
		}
		profileDir = filepath.Join(configDir, "soma", "hevy-chromium-profile")
	}

	return HevyConfig{
		ProfileDir: profileDir,
		ExportURL:  HevyExportURL,
		LoginURL:   HevyLoginURL,
		Timeout:    defaultHevyTimeout,
	}
}

// HevyAdapter automates Hevy Web via Playwright using a persistent Chromium profile.
// It never exposes browser cookies, profile contents, or credentials.
type HevyAdapter struct {
	cfg HevyConfig
}

func NewHevyAdapter(cfg HevyConfig) *HevyAdapter {
	if cfg.ExportURL == "" {
		cfg.ExportURL = HevyExportURL
	}
	if cfg.LoginURL == "" {
		cfg.LoginURL = HevyLoginURL
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = defaultHevyTimeout
	}
	return &HevyAdapter{cfg: cfg}
}

// ProvisionProfile opens a visible Chromium window so the user can manually log
// in to Hevy and persist the authenticated browser profile for future headless runs.
func (a *HevyAdapter) ProvisionProfile(ctx context.Context) error {
	if err := os.MkdirAll(a.cfg.ProfileDir, 0o700); err != nil {
		return eris.Wrap(err, "failed to create Hevy browser profile directory")
	}

	pw, err := playwright.Run()
	if err != nil {
		return eris.Wrap(err, "failed to start Playwright")
	}
	defer func() { _ = pw.Stop() }()

	browserCtx, err := pw.Chromium.LaunchPersistentContext(
		a.cfg.ProfileDir,
		playwright.BrowserTypeLaunchPersistentContextOptions{
			Headless: new(false),
		},
	)
	if err != nil {
		return eris.Wrap(err, "failed to launch visible Chromium with persistent profile")
	}
	defer func() { _ = browserCtx.Close() }()

	page, err := firstOrNewPage(browserCtx)
	if err != nil {
		return err
	}

	timeoutMs := float64(a.cfg.Timeout.Milliseconds())
	if _, err := page.Goto(a.cfg.LoginURL, playwright.PageGotoOptions{
		WaitUntil: playwright.WaitUntilStateDomcontentloaded,
		Timeout:   new(timeoutMs),
	}); err != nil {
		return eris.Wrap(err, "failed to navigate to Hevy login page")
	}

	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			if page.IsClosed() {
				return eris.New("browser closed before Hevy login completed")
			}
			currentURL := strings.ToLower(page.URL())
			if strings.Contains(currentURL, "hevy.com") && !isAuthURL(currentURL) {
				// Give browser a moment to flush session cookies/storage to the persistent profile.
				time.Sleep(1500 * time.Millisecond)
				return nil
			}
		}
	}
}

// ExportCSV launches headless Chromium with the persistent profile, navigates to
// the Hevy export page, captures the CSV download in memory, and closes Chromium.
func (a *HevyAdapter) ExportCSV(ctx context.Context) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	if err := os.MkdirAll(a.cfg.ProfileDir, 0o700); err != nil {
		return nil, eris.Wrap(err, "failed to prepare Hevy browser profile directory")
	}

	pw, err := playwright.Run()
	if err != nil {
		return nil, eris.Wrap(err, "failed to start Playwright")
	}
	defer func() { _ = pw.Stop() }()

	browserCtx, err := pw.Chromium.LaunchPersistentContext(
		a.cfg.ProfileDir,
		playwright.BrowserTypeLaunchPersistentContextOptions{
			Headless:        new(true),
			AcceptDownloads: new(true),
		},
	)
	if err != nil {
		return nil, eris.Wrap(err, "failed to launch headless Chromium")
	}
	defer func() { _ = browserCtx.Close() }()

	page, err := firstOrNewPage(browserCtx)
	if err != nil {
		return nil, err
	}

	timeoutMs := a.effectiveTimeoutMs(ctx)

	if _, err := page.Goto(a.cfg.ExportURL, playwright.PageGotoOptions{
		WaitUntil: playwright.WaitUntilStateDomcontentloaded,
		Timeout:   new(timeoutMs),
	}); err != nil {
		return nil, eris.Wrap(err, "failed to navigate to Hevy export page")
	}

	// Allow client-side auth redirects to settle before checking authentication state.
	_ = page.WaitForLoadState(playwright.PageWaitForLoadStateOptions{
		State:   playwright.LoadStateNetworkidle,
		Timeout: new(minFloat(timeoutMs, 10000)),
	})

	if isAuthPage(page) {
		// Chromium cannot open the same persistent profile twice, so close the
		// headless context before reopening it visibly for interactive login.
		if err := browserCtx.Close(); err != nil {
			return nil, eris.Wrap(err, "failed to close headless browser before interactive login")
		}
		browserCtx, err = pw.Chromium.LaunchPersistentContext(
			a.cfg.ProfileDir,
			playwright.BrowserTypeLaunchPersistentContextOptions{
				Headless:        new(false),
				AcceptDownloads: new(true),
			},
		)
		if err != nil {
			return nil, eris.Wrap(err, "failed to open visible Chromium for Hevy login")
		}
		page, err = firstOrNewPage(browserCtx)
		if err != nil {
			return nil, err
		}
		fmt.Println("Hevy login is required. Complete it in the browser window to continue exporting.")
		if _, err := page.Goto(a.cfg.LoginURL, playwright.PageGotoOptions{
			WaitUntil: playwright.WaitUntilStateDomcontentloaded,
			Timeout:   new(timeoutMs),
		}); err != nil {
			return nil, eris.Wrap(err, "failed to open Hevy login page")
		}
		if err := waitForHevyLogin(ctx, page, a.cfg.Timeout); err != nil {
			return nil, fmt.Errorf("%w: interactive login did not complete: %v", workout.ErrAuthExpired, err)
		}
		if _, err := page.Goto(a.cfg.ExportURL, playwright.PageGotoOptions{
			WaitUntil: playwright.WaitUntilStateDomcontentloaded,
			Timeout:   new(a.effectiveTimeoutMs(ctx)),
		}); err != nil {
			return nil, eris.Wrap(err, "failed to return to Hevy export page after login")
		}
	}

	exportBtn := page.Locator(
		"button:has-text('Export Workout Data')",
	).First()

	if err := exportBtn.WaitFor(playwright.LocatorWaitForOptions{
		State:   playwright.WaitForSelectorStateVisible,
		Timeout: new(minFloat(timeoutMs, 15000)),
	}); err != nil {
		if isAuthPage(page) {
			return nil, fmt.Errorf("%w: login is still required", workout.ErrAuthExpired)
		}
		return nil, eris.Wrapf(workout.ErrExportUnavailable, "export button not found: %v", err)
	}

	download, err := page.ExpectDownload(func() error {
		return exportBtn.Click(playwright.LocatorClickOptions{
			Timeout: new(timeoutMs),
		})
	}, playwright.PageExpectDownloadOptions{
		Timeout: new(timeoutMs),
	})
	if err != nil {
		return nil, eris.Wrapf(workout.ErrDownloadFailed, "capturing CSV download: %v", err)
	}

	if dlErr := download.Failure(); dlErr != nil {
		_ = download.Delete()
		return nil, eris.Wrapf(workout.ErrDownloadFailed, "download failed: %v", dlErr)
	}

	dlPath, err := download.Path()
	if err != nil {
		_ = download.Delete()
		return nil, eris.Wrapf(workout.ErrDownloadFailed, "reading download path: %v", err)
	}

	data, err := os.ReadFile(dlPath)
	_ = download.Delete()
	if err != nil {
		return nil, eris.Wrapf(workout.ErrDownloadFailed, "reading downloaded CSV into memory: %v", err)
	}

	return data, nil
}

func waitForHevyLogin(ctx context.Context, page playwright.Page, timeout time.Duration) error {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()

	for {
		if page.IsClosed() {
			return eris.New("browser closed before login completed")
		}
		if !isAuthPage(page) {
			// Let Hevy finish writing the authenticated session to the profile.
			time.Sleep(1500 * time.Millisecond)
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return eris.New("timed out waiting for login")
		case <-ticker.C:
		}
	}
}

func (a *HevyAdapter) effectiveTimeoutMs(ctx context.Context) float64 {
	d := a.cfg.Timeout
	if deadline, ok := ctx.Deadline(); ok {
		if remaining := time.Until(deadline); remaining > 0 && remaining < d {
			d = remaining
		}
	}
	return float64(d.Milliseconds())
}

func firstOrNewPage(browserCtx playwright.BrowserContext) (playwright.Page, error) {
	pages := browserCtx.Pages()
	if len(pages) > 0 {
		return pages[0], nil
	}
	page, err := browserCtx.NewPage()
	if err != nil {
		return nil, eris.Wrap(err, "failed to create browser page")
	}
	return page, nil
}

func isAuthPage(page playwright.Page) bool {
	if isAuthURL(strings.ToLower(page.URL())) {
		return true
	}

	pwInput := page.Locator("input[type='password']").First()
	count, err := pwInput.Count()
	if err == nil && count > 0 {
		if visible, vErr := pwInput.IsVisible(); vErr == nil && visible {
			return true
		}
	}

	return false
}

func isAuthURL(u string) bool {
	return strings.Contains(u, "/login")
}

func minFloat(a, b float64) float64 {
	if a < b {
		return a
	}
	return b
}
