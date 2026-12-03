//go:build windows

package main

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	wr "github.com/wailsapp/wails/v2/pkg/runtime"
	"io/fs"
)

//go:embed frontend
var appAssets embed.FS

//go:embed layout.js
var layoutScript string

//go:embed print.css
var printCSS string

type App struct{ ctx context.Context }

func (a *App) Save() (string, error) {
	input, err := wr.OpenFileDialog(a.ctx, wr.OpenDialogOptions{Title: "GFMを開く", Filters: []wr.FileFilter{{DisplayName: "Markdown", Pattern: "*.md;*.markdown"}}})
	if err != nil || input == "" {
		return "", err
	}
	name := strings.TrimSuffix(filepath.Base(input), filepath.Ext(input)) + ".pdf"
	output, err := wr.SaveFileDialog(a.ctx, wr.SaveDialogOptions{Title: "PDFを保存", DefaultFilename: name, Filters: []wr.FileFilter{{DisplayName: "PDF", Pattern: "*.pdf"}}})
	if err != nil || output == "" {
		return "", err
	}
	if !strings.EqualFold(filepath.Ext(output), ".pdf") {
		output += ".pdf"
	}
	if err := convert(a.ctx, input, output); err != nil {
		return "", err
	}
	return "保存しました　" + output, nil
}

func runChild(ctx context.Context, exe string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	data, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if e, ok := err.(*exec.ExitError); ok {
		return nil, fmt.Errorf("%s: %w: %s", filepath.Base(exe), err, strings.TrimSpace(string(e.Stderr)))
	}
	return data, err
}

func convert(ctx context.Context, input, output string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	dir := filepath.Dir(exe)
	input, err = filepath.Abs(input)
	if err != nil {
		return err
	}
	output, err = filepath.Abs(output)
	if err != nil {
		return err
	}
	if strings.EqualFold(input, output) {
		return fmt.Errorf("入力と出力のファイル名が同じです")
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	raw, err := runChild(ctx, filepath.Join(dir, "markview-render.exe"), input)
	if err != nil {
		return err
	}
	var doc struct{ HTML string }
	if err = json.Unmarshal(raw, &doc); err != nil {
		return fmt.Errorf("レンダラーの応答: %w", err)
	}
	if doc.HTML == "" {
		return fmt.Errorf("本文が空です")
	}
	var css strings.Builder
	for _, name := range []string{"tokens.css", "markdown.css", "chroma.css"} {
		data, err := os.ReadFile(filepath.Join(dir, "styles", name))
		if err != nil {
			return err
		}
		css.Write(data)
	}
	html := "<!doctype html><html lang=ja><meta charset=utf-8><meta http-equiv=\"Content-Security-Policy\" content=\"default-src 'none'; style-src 'unsafe-inline'; img-src data:\"><style>" + css.String() + printCSS + "</style><body><article id=source hidden>" + doc.HTML + "</article></body></html>"
	job, err := os.MkdirTemp(filepath.Dir(output), ".markview-print-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(job)
	if err = os.WriteFile(filepath.Join(job, "input.html"), []byte(html), 0600); err != nil {
		return err
	}
	if _, err = runChild(ctx, exe, "--print-worker", job); err != nil {
		return err
	}
	pdf, err := os.ReadFile(filepath.Join(job, "output.pdf"))
	if err != nil {
		return err
	}
	if len(pdf) < 5 || string(pdf[:5]) != "%PDF-" {
		return fmt.Errorf("WebView2からPDFを取得できませんでした")
	}
	ready := filepath.Join(job, "document.pdf")
	measured, err := os.ReadFile(filepath.Join(job, "layout.json"))
	if err != nil {
		return err
	}
	var layoutData sourceLayout
	if err = json.Unmarshal(measured, &layoutData); err != nil {
		return err
	}
	if err := preserveSourceText(pdf, ready, layoutData); err != nil {
		return fmt.Errorf("PDFの文字対応を保存できませんでした: %w", err)
	}
	layout := strings.TrimSuffix(output, filepath.Ext(output)) + "-layout.json"
	if err = os.Rename(filepath.Join(job, "layout.json"), layout); err != nil {
		return err
	}
	return os.Rename(ready, output)
}

func run() error {
	if len(os.Args) == 3 && os.Args[1] == "--print-worker" {
		return printWorker(os.Args[2])
	}
	app := &App{}
	assets, err := fs.Sub(appAssets, "frontend")
	if err != nil {
		return err
	}
	probe := len(os.Args) == 4 && os.Args[1] == "--probe"
	var result error
	done := make(chan error, 1)
	settings := &options.App{Title: "MarkView PDF", Width: 560, Height: 260, StartHidden: probe, AssetServer: &assetserver.Options{Assets: assets}, Bind: []interface{}{app},
		OnStartup: func(ctx context.Context) { app.ctx = ctx }}
	if probe {
		settings.OnDomReady = func(ctx context.Context) {
			go func() {
				done <- convert(ctx, os.Args[2], os.Args[3])
				wr.Quit(ctx)
			}()
		}
	}
	if err = wails.Run(settings); err != nil {
		return err
	}
	if probe {
		select {
		case result = <-done:
		default:
			result = fmt.Errorf("検証の完了前にウィンドウが閉じました")
		}
	}
	return result
}

func main() {
	api.DisableConfigDir()
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
