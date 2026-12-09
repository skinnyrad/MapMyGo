package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"mapmygo/internal/inputs"
	"mapmygo/internal/render"
	"mapmygo/internal/server"
	"mapmygo/internal/source"
	"mapmygo/internal/style"
)

// defaultPort is 3857, the EPSG code of Web Mercator, which XYZ tiles use. It is
// outside the ports that development servers and Kismet (2501, 3501) default to.
const defaultPort = 3857

func runServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	stylePath := fs.String("style", "", "style JSON used to render vector tiles (default: built-in style)")
	host := fs.String("host", "127.0.0.1", "address to listen on")
	port := fs.Int("port", defaultPort, "port to listen on (0 picks a free port)")
	cacheMB := fs.Int("cache-mb", 256, "in-memory cache for rendered tiles, in MB")
	workers := fs.Int("render-workers", runtime.NumCPU(), "maximum number of tiles rendered at once")
	tileSize := fs.Int("tile-size", 256, "size of rendered vector tiles in pixels")
	noOverzoom := fs.Bool("no-overzoom", false, "do not render tiles above the file's maxzoom; show the grey no-data tile instead")
	cors := fs.String("cors", "*", `Access-Control-Allow-Origin value so other sites can load tiles ("*" for any origin, "off" to disable)`)
	publicURL := fs.String("public-url", "", "external base URL for links in TileJSON and the style, e.g. https://maps.example.com (default: taken from the request)")
	setUsage(fs, "Usage: mapmygo serve [flags] tiles.mbtiles|tiles.pmtiles", "Serve flags:", "style", "host", "port", "cache-mb", "render-workers", "tile-size", "no-overzoom", "cors", "public-url")
	positional, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(positional) != 1 {
		return usageErr(fs, "")
	}
	tilesPath := positional[0]
	if _, err := inputs.Require(tilesPath, inputs.MBTiles, inputs.PMTiles); err != nil {
		return usageErr(fs, "%v", err)
	}
	if *tileSize <= 0 {
		return usageErr(fs, "--tile-size must be positive")
	}
	if *port < 0 || *port > 65535 {
		return usageErr(fs, "--port must be between 0 and 65535, not %d", *port)
	}
	corsOrigin := *cors
	if strings.EqualFold(corsOrigin, "off") {
		corsOrigin = ""
	}
	if *publicURL != "" {
		u, err := url.Parse(*publicURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return usageErr(fs, "--public-url must be an http:// or https:// URL")
		}
	}

	src, err := source.Open(tilesPath)
	if err != nil {
		return err
	}
	defer src.Close()

	meta := src.Metadata()
	slog.Info("opened tiles",
		"file", tilesPath,
		"format", string(meta.Format),
		"minzoom", meta.MinZoom,
		"maxzoom", meta.MaxZoom,
	)

	var renderer *render.Renderer
	var styleJSON []byte
	if meta.Format.IsVector() {
		st, err := loadStyle(*stylePath)
		if err != nil {
			return err
		}
		warnStyle(st, meta)
		renderer = render.New(st, *tileSize)
		if styleJSON, err = readStyleJSON(*stylePath); err != nil {
			return err
		}
	} else if *stylePath != "" {
		slog.Warn("--style ignored: tiles are raster", "format", string(meta.Format))
	}

	srv, err := server.New(server.Config{
		Source:        src,
		Renderer:      renderer,
		TileSize:      *tileSize,
		CacheBytes:    int64(*cacheMB) << 20,
		RenderWorkers: *workers,
		NoOverzoom:    *noOverzoom,
		StyleJSON:     styleJSON,
		CORSOrigin:    corsOrigin,
		PublicURL:     *publicURL,
	})
	if err != nil {
		return err
	}

	// Listen before logging any URL, so a busy port is reported at once and
	// --port 0 shows the port that was picked.
	ln, err := net.Listen("tcp", net.JoinHostPort(*host, strconv.Itoa(*port)))
	if err != nil {
		if errors.Is(err, syscall.EADDRINUSE) {
			return usageErr(fs, "port %d is already in use; choose another with --port (--port 0 picks a free one)", *port)
		}
		return err
	}
	defer ln.Close()
	addr := ln.Addr().String()
	httpSrv := &http.Server{
		Handler:           srv.Router(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() { errCh <- httpSrv.Serve(ln) }()
	// The labels share a width so the URLs start in the same column.
	endpoint := func(label, path string) {
		slog.Info(fmt.Sprintf("%-12s", label), "url", "http://"+addr+path)
	}
	endpoint("raster tiles", "/tiles/{z}/{x}/{y}")
	if meta.Format.IsVector() {
		endpoint("vector tiles", "/vector/{z}/{x}/{y}")
	}
	endpoint("map viewer", "/")

	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
	}

	slog.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return httpSrv.Shutdown(shutdownCtx)
}

// readStyleJSON returns the raw style document that loadStyle parsed, for the
// vector viewer to hand to MapLibre.
func readStyleJSON(path string) ([]byte, error) {
	if path == "" {
		return style.DefaultJSON(), nil
	}
	return os.ReadFile(path)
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
