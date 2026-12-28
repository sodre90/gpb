package web

import (
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

func clickAndWaitForLoad(t *testing.T, browser context.Context, selector string) {
	t.Helper()
	loaded := make(chan struct{}, 1)
	subCtx, cancel := context.WithCancel(browser)
	defer cancel()
	chromedp.ListenTarget(subCtx, func(ev any) {
		if _, ok := ev.(*page.EventLoadEventFired); ok {
			select {
			case loaded <- struct{}{}:
			default:
			}
		}
	})
	if err := chromedp.Run(browser, chromedp.Click(selector, chromedp.ByQuery)); err != nil {
		t.Fatalf("clicking %s: %v", selector, err)
	}
	select {
	case <-loaded:
	case <-time.After(30 * time.Second):
		t.Fatalf("timed out waiting for page load after clicking %s", selector)
	}
}

//	GPB_BROWSER=1 go test -v ./internal/web/ -run TestVaultDirectory
func TestVaultDirectoryDropAndSealInBrowser(t *testing.T) {
	if os.Getenv("GPB_BROWSER") == "" {
		t.Skip("set GPB_BROWSER=1 to drive a real browser")
	}

	server, _ := newVaultTestServer(t)
	site := httptest.NewServer(server.Handler())
	defer site.Close()

	browser, done := openBrowser(t)
	defer done()

	var jsErrors []string
	chromedp.ListenTarget(browser, func(ev any) {
		switch e := ev.(type) {
		case *runtime.EventExceptionThrown:
			jsErrors = append(jsErrors, e.ExceptionDetails.Text)
		}
	})

	logIn(t, browser, site.URL)

	// Initialize the vault through the web UI (lands on unlocked /vault).
	if err := chromedp.Run(browser,
		chromedp.Navigate(site.URL+"/vault"),
		chromedp.WaitVisible(`#vault-init-passphrase`),
		chromedp.SendKeys(`#vault-init-passphrase`, testVaultPass),
		chromedp.SendKeys(`#vault-init-confirm`, testVaultPass),
		chromedp.Click(`form[action="/vault/init"] button[type="submit"]`),
		chromedp.WaitVisible(`form[action="/vault/upload"] [data-dropzone]`),
	); err != nil {
		t.Fatalf("initializing vault in browser: %v", err)
	}

	// Simulate a recursive folder drop where Day 1 has >100 entries delivered across
	// multiple readEntries batches, plus a .DS_Store file and a __MACOSX directory.
	dropUnlockedJS := `
		(function () {
			function makeFileEntry(name, fullPath, body) {
				return {
					isFile: true,
					isDirectory: false,
					name: name,
					fullPath: fullPath,
					file: function (cb) {
						cb(new File([body], name, { type: "text/plain" }));
					}
				};
			}
			function makeDirEntry(name, children) {
				return {
					isFile: false,
					isDirectory: true,
					name: name,
					createReader: function () {
						let offset = 0;
						return {
							readEntries: function (cb) {
								const batch = children.slice(offset, offset + 45);
								offset += batch.length;
								setTimeout(() => cb(batch), 0);
							}
						};
					}
				};
			}
			const many = [];
			for (let i = 0; i < 105; i++) {
				many.push(makeFileEntry("note-" + i + ".txt", "/Trip/Day 1/note-" + i + ".txt", "body-" + i));
			}
			many.push(makeFileEntry(".DS_Store", "/Trip/Day 1/.DS_Store", "junk"));
			const macosx = makeDirEntry("__MACOSX", [makeFileEntry("._ghost.txt", "/Trip/__MACOSX/._ghost.txt", "junk")]);
			const day1 = makeDirEntry("Day 1", many);
			const broken = {
				isFile: true,
				isDirectory: false,
				name: "unreadable.txt",
				fullPath: "/Trip/Day 2/unreadable.txt",
				file: function (_cb, errCb) {
					errCb(new Error("permission denied"));
				}
			};
			const day2 = makeDirEntry("Day 2", [makeFileEntry("second.txt", "/Trip/Day 2/second.txt", "two"), broken]);
			const root = makeDirEntry("Trip", [day1, day2, macosx]);

			const zone = document.querySelector('form[action="/vault/upload"] [data-dropzone]');
			const ev = new Event("drop", { bubbles: true, cancelable: true });
			Object.defineProperty(ev, "dataTransfer", {
				value: {
					items: [{ kind: "file", webkitGetAsEntry: () => root }],
					files: []
				}
			});
			zone.dispatchEvent(ev);
		})();
	`
	if err := chromedp.Run(browser,
		chromedp.Evaluate(dropUnlockedJS, nil),
		chromedp.Poll(`document.querySelector('form[action="/vault/upload"] [data-dropzone-summary]').textContent.includes("106 files")`, nil, chromedp.WithPollingTimeout(10*time.Second)),
	); err != nil {
		t.Fatalf("simulating unlocked multi-batch folder drop: %v", err)
	}

	var summary string
	var renderedItems int
	var hasMoreRow bool
	var firstMeta string
	if err := chromedp.Run(browser,
		chromedp.Text(`form[action="/vault/upload"] [data-dropzone-summary]`, &summary),
		chromedp.Evaluate(`document.querySelectorAll('form[action="/vault/upload"] .dropzone-item').length`, &renderedItems),
		chromedp.Evaluate(`Boolean(document.querySelector('form[action="/vault/upload"] .dropzone-item-more'))`, &hasMoreRow),
		chromedp.Text(`form[action="/vault/upload"] .dropzone-item .dropzone-item-info .small`, &firstMeta),
	); err != nil {
		t.Fatalf("reading dropzone preview state: %v", err)
	}
	if !strings.Contains(summary, "106 files") || !strings.Contains(summary, "2 folder albums") {
		t.Errorf("unexpected preview summary: %q", summary)
	}
	if renderedItems != 100 || !hasMoreRow {
		t.Errorf("expected 100 rendered preview items plus more row, got items=%d more=%v", renderedItems, hasMoreRow)
	}
	if !strings.Contains(firstMeta, "Trip / Day 1") {
		t.Errorf("expected first item preview to show album label 'Trip / Day 1', got %q", firstMeta)
	}

	// Submit the unlocked folder upload and wait for redirect back to /vault with created albums.
	clickAndWaitForLoad(t, browser, `form[action="/vault/upload"] button[type="submit"]`)
	var afterUploadText string
	if err := chromedp.Run(browser, chromedp.Text(`body`, &afterUploadText)); err != nil {
		t.Fatalf("reading vault page after folder upload: %v", err)
	}
	for _, want := range []string{"106 files", "2 folder albums", "Trip / Day 1", "Trip / Day 2", "note-104.txt", "second.txt"} {
		if !strings.Contains(afterUploadText, want) {
			t.Errorf("expected %q on /vault after upload", want)
		}
	}

	// Lock the vault and simulate a folder drop into the locked seal dropzone.
	dropSealJS := `
		(function () {
			function makeFileEntry(name, fullPath, body) {
				return {
					isFile: true,
					isDirectory: false,
					name: name,
					fullPath: fullPath,
					file: function (cb) {
						cb(new File([body], name, { type: "text/plain" }));
					}
				};
			}
			function makeDirEntry(name, children) {
				return {
					isFile: false,
					isDirectory: true,
					name: name,
					createReader: function () {
						let done = false;
						return {
							readEntries: function (cb) {
								if (done) { cb([]); return; }
								done = true;
								cb(children);
							}
						};
					}
				};
			}
			const root = makeDirEntry("LockedDir", [
				makeFileEntry("sealed.txt", "/LockedDir/sealed.txt", "secret"),
				makeFileEntry("Thumbs.db", "/LockedDir/Thumbs.db", "junk")
			]);
			const zone = document.querySelector('form[action="/vault/seal"] [data-dropzone]');
			const ev = new Event("drop", { bubbles: true, cancelable: true });
			Object.defineProperty(ev, "dataTransfer", {
				value: {
					items: [{ kind: "file", webkitGetAsEntry: () => root }],
					files: []
				}
			});
			zone.dispatchEvent(ev);
		})();
	`
	clickAndWaitForLoad(t, browser, `form[action="/vault/lock"] button[type="submit"]`)
	if err := chromedp.Run(browser,
		chromedp.WaitVisible(`form[action="/vault/seal"] [data-dropzone]`),
		chromedp.Evaluate(dropSealJS, nil),
		chromedp.Poll(`document.querySelector('form[action="/vault/seal"] [data-dropzone-summary]').textContent.includes("LockedDir")`, nil, chromedp.WithPollingTimeout(10*time.Second)),
	); err != nil {
		t.Fatalf("simulating locked seal folder drop: %v", err)
	}

	var sealSummary string
	if err := chromedp.Run(browser,
		chromedp.Text(`form[action="/vault/seal"] [data-dropzone-summary]`, &sealSummary),
	); err != nil {
		t.Fatalf("reading seal dropzone summary: %v", err)
	}
	if !strings.Contains(sealSummary, "1 file") || !strings.Contains(sealSummary, "on unlock") {
		t.Errorf("unexpected seal summary: %q", sealSummary)
	}

	clickAndWaitForLoad(t, browser, `form[action="/vault/seal"] button[type="submit"]`)
	var afterSealText string
	var sealLocation string
	if err := chromedp.Run(browser,
		chromedp.Text(`body`, &afterSealText),
		chromedp.Location(&sealLocation),
		chromedp.SendKeys(`#vault-unlock-passphrase`, testVaultPass),
	); err != nil {
		t.Fatalf("reading vault page after seal: %v", err)
	}
	if !strings.Contains(afterSealText, "Sealed 1 file into the inbox") || !strings.Contains(afterSealText, "1 folder album") {
		t.Errorf("unexpected seal notice on /vault: %q", afterSealText)
	}
	if strings.Contains(sealLocation, "LockedDir") {
		t.Errorf("vault seal redirect URL leaked album name: %q", sealLocation)
	}

	clickAndWaitForLoad(t, browser, `form[action="/vault/unlock"] button[type="submit"]`)
	var bodyText string
	if err := chromedp.Run(browser, chromedp.Text(`body`, &bodyText)); err != nil {
		t.Fatalf("reading final vault body: %v", err)
	}
	for _, want := range []string{"107 items", "LockedDir", "sealed.txt"} {
		if !strings.Contains(bodyText, want) {
			t.Errorf("expected %q on /vault after unlocking sealed folder", want)
		}
	}
	for _, junk := range []string{".DS_Store", "._ghost.txt", "Thumbs.db", "__MACOSX"} {
		if strings.Contains(bodyText, junk) {
			t.Errorf("unexpected junk name %q visible on /vault", junk)
		}
	}
	if len(jsErrors) > 0 {
		t.Fatalf("browser reported JavaScript errors: %v", fmt.Sprint(jsErrors))
	}
}
