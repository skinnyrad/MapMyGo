<h1 align="center">MapMyGo</h1>

<p align="center">
  <img src="internal/server/web/favicon.svg" alt="MapMyGo" width="200" height="200">
</p>

<p align="center">
  <a href="https://github.com/skinnyrad/MapMyGo/actions/workflows/ci.yml"><img src="https://github.com/skinnyrad/MapMyGo/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <a href="https://github.com/skinnyrad/MapMyGo/releases/latest"><img src="https://img.shields.io/github/v/release/skinnyrad/MapMyGo" alt="Latest release"></a>
</p>

A local map pipeline in one binary. MapMyGo takes OpenStreetMap data from download to a running tile server, with nothing to install besides itself:

- **Convert**: build vector MBTiles from OSM PBF extracts (for example from [Geofabrik](https://download.geofabrik.de/)), with optional ocean polygons.
- **Analyze**: inspect PBF, shapefile, MBTiles, PMTiles and GeoJSON files.
- **Edit**: add more data to an MBTiles file, or remove features by rule.
- **Serve**: serve MBTiles or PMTiles as raster PNG tiles, raw vector tiles, TileJSON and a ready-to-use MapLibre style.
- **View**: a built-in MapLibre and Leaflet map viewer. Everything it needs is embedded, so it works offline.

It was built to give tools like [Kismet](https://www.kismetwireless.net/) a local basemap for plotting wardriving data without depending on an online tile provider. Other tools are more full featured at any one of these steps. The point of MapMyGo is that the whole path is one program.

## Install

Download the archive for your system from the [latest release](https://github.com/skinnyrad/MapMyGo/releases/latest), unpack it, and run `mapmygo`. Builds are published for:

| System | Archive |
|---|---|
| Linux, x86-64 | `mapmygo_linux_amd64.tar.gz` |
| Linux, arm64 | `mapmygo_linux_arm64.tar.gz` |
| macOS, Intel | `mapmygo_macos_amd64.tar.gz` |
| macOS, Apple silicon | `mapmygo_macos_arm64.tar.gz` |
| Windows, x86-64 | `mapmygo_windows_amd64.zip` |
| Windows, arm64 | `mapmygo_windows_arm64.zip` |

The names carry no version, so a fixed URL always fetches the newest release, for scripts:

```sh
curl -fsSL https://github.com/skinnyrad/MapMyGo/releases/latest/download/mapmygo_linux_amd64.tar.gz | tar -xz mapmygo
./mapmygo --version
```

Each release has a `checksums.txt` with SHA-256 sums. The binaries are not code-signed or notarized, so macOS and Windows may warn the first time you run one.

To build from source instead, you need Go 1.26 or newer. There is no CGO dependency (SQLite is pure Go):

```sh
go build -o mapmygo .
```

## Quick start

```sh
# 1. Download an extract (any .osm.pbf works)
curl -LO https://download.geofabrik.de/north-america/us/alabama-latest.osm.pbf

# 2. Convert it to vector tiles (opens an interactive menu to pick layers and zooms)
./mapmygo create -o alabama.mbtiles alabama-latest.osm.pbf

#    ...or skip the menu and use the defaults
./mapmygo create -d -o alabama.mbtiles alabama-latest.osm.pbf

# 3. Serve it and open http://127.0.0.1:3857/
./mapmygo serve alabama.mbtiles
```

`mapmygo tiles.mbtiles` is shorthand for `mapmygo serve tiles.mbtiles`.

Ocean polygons ([water-polygons-split-4326](https://osmdata.openstreetmap.de/data/water-polygons.html) or Natural Earth, as a `.shp` or a zip containing one) can be given to `create` next to the PBF files, or added later with `add`.

## Commands

| Command | What it does |
|---|---|
| `serve` | Serve an MBTiles or PMTiles file over HTTP, with a map viewer |
| `create` | Build a new MBTiles file from OSM PBF files (and optional ocean polygons) |
| `add` | Add data from PBF files or ocean polygons to an existing MBTiles file |
| `modify` | Remove features from an MBTiles file by rule |
| `info` | Show what is in a file: PBF, ocean polygons, MBTiles, PMTiles, or GeoJSON |

Input types are recognised by content, not by file extension. Run `mapmygo <command> --help` for every flag. The most useful ones:

**`serve`**

| Flag | Default | |
|---|---|---|
| `--host` | `127.0.0.1` | Address to listen on. Use `0.0.0.0` to serve the network (there is no authentication or TLS) |
| `--port` | `3857` | Port to listen on (`0` picks a free port) |
| `--style` | built-in | Style JSON used to render vector tiles |
| `--cors` | `*` | `Access-Control-Allow-Origin` value; `off` disables CORS headers |
| `--public-url` | from the request | External base URL used in TileJSON and the style |
| `--tile-size` | `256` | Size of rendered raster tiles in pixels |
| `--cache-mb` | `256` | In-memory cache for rendered tiles |
| `--render-workers` | CPU count | Maximum tiles rendered at once |
| `--no-overzoom` | off | Show a grey no-data tile above the file's maxzoom instead of re-rendering |

**`create`**: `-o/--output`, `--min-zoom`, `--max-zoom`, `--workers`, `--memory-limit` (GB, default 8), `--temp-dir`, `--ignore-storage-limit`. Large extracts are processed through temporary files on disk, so conversion does not need the whole extract in RAM.

**`add`**: `--on-conflict merge|replace|skip`, `--ocean-area regional|bounded|worldwide`, plus the zoom and worker flags.

**`info`**: `-a/--all` reads the whole file for element counts, layers and features. It is slow on large files.

### Config files

`create`, `add` and `modify` run an interactive menu unless told otherwise:

| Flag | |
|---|---|
| `-c, --config file.yaml` | Run with the settings in the file, no menu |
| `-d, --default-config` | Run with the defaults, no menu |
| `-l, --load-config file.yaml` | Open the menu with the file loaded |
| `-s, --save-config file.yaml` | Save the final settings |
| `-g, --generate-config file.yaml` | Open the menu and save a config, without input files (`create`, `add`) |

A config file only needs the settings that differ from the defaults:

```yaml
name: Alabama
attribution: © OpenStreetMap contributors
min_zoom: 0
max_zoom: 14
layers:
  building:
    by_area: true        # polygons appear at the zoom their size gives them
  poi:
    classes:
      restaurant: 15     # first zoom the class appears at
      toilets: off       # leave it out of the tiles
modify:                  # used by `mapmygo modify`
  - layer: poi
    where: ["==", "class", "toilets"]   # Mapbox filter syntax
    zoom: [0, 14]                     # inclusive range
    action: remove
```

Unknown layer names are rejected with the line number and the list of valid layers. Use `-g` to see every layer and class.

## HTTP endpoints

| Endpoint | Notes |
|---|---|
| `/` | Map viewer. MapLibre for vector files, Leaflet for raster files |
| `/raster` | Leaflet viewer on the raster tiles (vector files too) |
| `/tiles/{z}/{x}/{y}.png` | Raster tiles. Vector files are rendered server-side, with the same POI icons as the MapLibre view, and cached |
| `/tilejson.json` | TileJSON for the raster tiles |
| `/vector/{z}/{x}/{y}.pbf` | Raw vector tiles (vector files only) |
| `/vector.json` | TileJSON for the vector tiles, with `vector_layers` |
| `/style.json` | MapLibre style pointing at this server's tiles, glyphs and sprites |
| `/fonts/{fontstack}/{range}.pbf` | Embedded glyphs (Noto Sans Regular, Bold, Italic; Latin ranges) |
| `/sprites/sprite[@2x].{json,png}` | Embedded POI icon sprites (also used by the raster renderer) |

Vector tiles can be overzoomed beyond the file's maxzoom, by the server for raster tiles and by MapLibre for vector tiles.

### Using it from other applications

- **Leaflet / OpenLayers**: use `http://host:3857/tiles/{z}/{x}/{y}.png`.
- **MapLibre GL JS**: use `style: "http://host:3857/style.json"`, or add `http://host:3857/vector.json` as a vector source in your own style (you then supply your own glyphs and sprite URLs; both are served here).
- **Other origins**: CORS is enabled for any origin by default, so a page served from elsewhere can load tiles directly. Restrict it with `--cors https://app.example.com` or turn it off with `--cors off`.
- **Behind a reverse proxy**: the links in TileJSON and the style are built from `X-Forwarded-Proto` and `X-Forwarded-Host` when present. To be explicit, pass `--public-url https://maps.example.com`. If you serve under a sub-path, include it in the URL.

## Limitations

- `create`, `add` and `modify` write MBTiles only. PMTiles is read by `serve` and `info` but not produced.
- The server has no authentication or TLS. Keep it on `127.0.0.1` or put it behind a proxy.
- Vector tiles are rasterised in software on the CPU. A cold cache at high zoom is the slowest case.
- Kismet or WiGLE data is not ingested yet. MapMyGo currently provides the basemap only.

## Third-party components

Embedded in the binary: [Leaflet](https://leafletjs.com/) (BSD-2-Clause), [MapLibre GL JS](https://maplibre.org/) 5.24.1 (BSD-3-Clause), [KlokanTech Noto Sans glyphs](https://github.com/klokantech/klokantech-gl-fonts) (see `internal/server/web/glyphs/README.md`) and [Maki](https://github.com/mapbox/maki) icons (CC0), which the sprite sheets are built from.

Map data comes from [OpenStreetMap](https://www.openstreetmap.org/copyright) contributors (ODbL), and the conversion schema follows [tilemaker](https://github.com/systemed/tilemaker)'s OpenMapTiles profile. Keep the attribution when you publish maps made from it.

## Development

```sh
go vet ./... && go test ./...
```

The POI sprite sheets in `internal/sprites/data/` are generated, and are read by both the `/sprites/` endpoint and the raster renderer (`internal/sprites`). To rebuild them after changing the icon list in `tools/spritegen/main.go`:

```sh
cd tools/spritegen && go run . -out ../../internal/sprites/data
```
