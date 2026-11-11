package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"strconv"
	"syscall"
	"time"

	"mapmygo/internal/render"
	"mapmygo/internal/server"
	"mapmygo/internal/source"
	"mapmygo/internal/style"
)

func main() {
	if len(os.Args) < 2 {
		usage(os.Stderr)
		os.Exit(2)
	}

	var err error
	switch os.Args[1] {
	case "serve":
		err = runServe(os.Args[2:])
	case "help", "-h", "--help":
		usage(os.Stdout)
		return
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n", os.Args[1])
		usage(os.Stderr)
		os.Exit(2)
	}
	if err != nil {
		slog.Error("mapmygo failed", "err", err)
		os.Exit(1)
	}
}

func usage(w io.Writer) {
	fmt.Fprintln(w, `Usage: mapmygo <command> [flags]

Commands:
  serve    Serve tiles from an MBTiles or PMTiles file over HTTP

Run "mapmygo serve -h" for serve flags.`)
}

func runServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	tilesPath := fs.String("tiles", "", "path to a .mbtiles or .pmtiles file (required)")
	stylePath := fs.String("style", "", "style JSON used to render vector tiles (default: built-in style)")
	host := fs.String("host", "127.0.0.1", "address to listen on")
	port := fs.Int("port", 8080, "port to listen on")
	cacheMB := fs.Int("cache-mb", 256, "in-memory cache for rendered tiles, in MB")
	workers := fs.Int("render-workers", runtime.NumCPU(), "maximum number of tiles rendered at once")
	tileSize := fs.Int("tile-size", 256, "size of rendered vector tiles in pixels")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *tilesPath == "" {
		fs.Usage()
		return errors.New("--tiles is required")
	}
	if *tileSize <= 0 {
		return errors.New("--tile-size must be positive")
	}

	src, err := source.Open(*tilesPath)
	if err != nil {
		return err
	}
	defer src.Close()

	meta := src.Metadata()
	slog.Info("opened tiles",
		"file", *tilesPath,
		"format", string(meta.Format),
		"minzoom", meta.MinZoom,
		"maxzoom", meta.MaxZoom,
	)

	var renderer *render.Renderer
	if meta.Format.IsVector() {
		st, err := loadStyle(*stylePath)
		if err != nil {
			return err
		}
		warnStyle(st, meta)
		renderer = render.New(st, *tileSize)
	} else if *stylePath != "" {
		slog.Warn("--style ignored: tiles are raster", "format", string(meta.Format))
	}

	srv, err := server.New(server.Config{
		Source:        src,
		Renderer:      renderer,
		TileSize:      *tileSize,
		CacheBytes:    int64(*cacheMB) << 20,
		RenderWorkers: *workers,
	})
	if err != nil {
		return err
	}

	httpSrv := &http.Server{
		Addr:              net.JoinHostPort(*host, strconv.Itoa(*port)),
		Handler:           srv.Router(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() { errCh <- httpSrv.ListenAndServe() }()
	slog.Info("serving tiles", "url", fmt.Sprintf("http://%s/tiles/{z}/{x}/{y}", httpSrv.Addr))

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
	}

	slog.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return httpSrv.Shutdown(shutdownCtx)
}

func loadStyle(path string) (*style.Style, error) {
	if path == "" {
		return style.Default()
	}
	return style.Load(path)
}

func warnStyle(st *style.Style, meta source.Metadata) {
	for _, s := range st.Skipped {
		slog.Warn("skipping unsupported style layer", "layer", s)
	}
	if len(meta.VectorLayers) == 0 {
		return
	}
	available := make(map[string]bool, len(meta.VectorLayers))
	for _, name := range meta.VectorLayers {
		available[name] = true
	}
	for _, name := range st.SourceLayers() {
		if !available[name] {
			slog.Warn("style source-layer not found in tiles", "source-layer", name)
		}
	}
}
