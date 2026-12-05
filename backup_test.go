package main

import (
	"os"
	"strings"
	"testing"
)

// Round 15: 配置导入/导出 — the last designed-but-unbuilt feature.
// These pins cover the wiring: the 配置备份 panel on the 源管理 page
// with its two buttons and one-line explanation, the app's own
// import-confirmation modal (exact copy Si approved), the JS flow
// through the host bindings (dialog on the Go side, state re-init on
// success, the 欢迎回来 toast), and the native-dialog machinery in
// the Windows GUI layer (comdlg32 save/open dialogs + both bindings).
// The format itself is pinned at store level in internal/app.
func TestConfigBackupFrontend(t *testing.T) {
	html, err := os.ReadFile("web/index.html")
	if err != nil {
		t.Fatal(err)
	}
	htmlText := string(html)
	js, err := os.ReadFile("web/app.js")
	if err != nil {
		t.Fatal(err)
	}
	jsText := string(js)
	gui, err := os.ReadFile("gui_windows.go")
	if err != nil {
		t.Fatal(err)
	}
	guiText := string(gui)

	// The panel lives on the sources page (between the sources view
	// opening and the settings view), with both buttons and the
	// one-line explanation.
	srcAt := strings.Index(htmlText, `id="view-sources"`)
	setAt := strings.Index(htmlText, `id="view-settings"`)
	panelAt := strings.Index(htmlText, "配置备份")
	if srcAt < 0 || setAt < 0 || panelAt < srcAt || panelAt > setAt {
		t.Fatal("the 配置备份 panel should sit inside the sources view")
	}
	for _, want := range []string{
		`id="exportCfgBtn"`, "导出配置",
		`id="importCfgBtn"`, "导入配置",
		"把你的源、收藏和设置打包带走，换电脑也不怕",
	} {
		if !strings.Contains(htmlText, want) {
			t.Errorf("sources page should carry %q", want)
		}
	}

	// The import confirmation is the app's own modal, with the exact
	// agreed copy and 再想想 / 确定导入 buttons.
	for _, want := range []string{
		`id="importModal"`,
		"导入会把现在的源、收藏和设置都换成备份里的样子。别怕，我会先把你现在的配置另存一份。",
		`id="importCancel"`, "再想想",
		`id="importConfirm"`, "确定导入",
	} {
		if !strings.Contains(htmlText, want) {
			t.Errorf("page should carry the import modal piece %q", want)
		}
	}

	// JS: export goes straight to the host binding and toasts its
	// reply; import asks via the modal first, then calls its binding;
	// success re-initializes the whole state and toasts 欢迎回来.
	for _, want := range []string{
		"window.litevExportConfig",
		"window.litevImportConfig",
		"$('#importModal').classList.remove('hidden')",
		"r === 'imported'",
		"function reinitAfterImport()",
		"toast('导入好啦，欢迎回来')",
	} {
		if !strings.Contains(jsText, want) {
			t.Errorf("app.js should contain %q", want)
		}
	}
	// The re-init path re-runs the normal data pulls (settings, store
	// cache, home pictures), not some backup-only shortcut.
	reAt := strings.Index(jsText, "async function reinitAfterImport()")
	if reAt < 0 {
		t.Fatal("reinitAfterImport not found")
	}
	for _, want := range []string{
		"api('/api/settings')", "applySettings()",
		"refreshStoreCache()", "loadHomePics()", "renderSourcesPage()",
	} {
		if !strings.Contains(jsText[reAt:], want) {
			t.Errorf("reinitAfterImport should run %q", want)
		}
	}

	// GUI layer: both bindings exist and the native dialogs are real
	// comdlg32 calls (never WebView2 download behavior).
	for _, want := range []string{
		`"litevExportConfig"`, `"litevImportConfig"`,
		"comdlg32.dll", "GetSaveFileNameW", "GetOpenFileNameW",
		"/api/backup/export", "/api/backup/import",
	} {
		if !strings.Contains(guiText, want) {
			t.Errorf("gui_windows.go should contain %q", want)
		}
	}
}
