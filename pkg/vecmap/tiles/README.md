# tiles

Toolkit-neutral composition of prepared tile scenes. `Set` combines retained
resource identity, fallback coverage, layer ordering, world instances and
cross-tile symbol placement. It builds without Qt or cgo and adds no dependency.

A preparation worker owns the Set. `Prepare` and `Prepared.Build` now provide the
upstream decoding, style evaluation and scene packing; the caller supplies loaded
font/sprite assets. The package does no I/O and starts no goroutines. Backend
readiness still belongs to `retained.Worker` and its native adapter.

```go
set, err := tiles.New(retained.Limits{})
// Handle err. prepared is an immutable *tiles.Fragment.
err = set.Apply([]tiles.Change{{Tile: tileID, Fragment: prepared}})

// previous is eligible continuity from the acknowledged Current snapshot.
target, err := set.Select(view.VisibleTileCover(camera), previous, camera, 0)
// Handle err before publication.
accepted := worker.SetTargetWithData(generation, target.Scene, target)
```

Use `retained.NewWorkerWithData[*tiles.Snapshot]` for this handoff. A consumed
packet's `CurrentData.Frame(latestCamera)` pairs Current with its own transform
slots. Return eligible Current coverage to the producer through its mailbox;
don't read or mutate Set from a render callback. Initial worker startup uses
`RestartWithData(target.Scene, target)` and an empty native namespace.

## Generic tile preparation

```go
prepared, err := tiles.Prepare(pbf, layers, tiles.PrepareOptions{
    Tile: tileID, Zoom: styleZoom, Indexed: true,
})
// Handle err. Discover font stacks/ranges from prepared.TextRequests(), then
// load/decode assets outside this package.
built, err := prepared.Build(tiles.Assets{
    Fonts: decodedFonts,
    Sprite: spriteLookup,
    SpriteEntry: spriteMetadata,
    // Optional compatibility policy; nil means no non-SDF collision readiness.
    FallbackEligible: glyph.LegacyFallbackEligible,
})
// Handle err before publishing the immutable fragment.
err = set.Apply([]tiles.Change{{Tile: tileID, Fragment: built.Fragment}})
```

`PrepareOptions.Coarser` prepares a tile that is drawn that many zoom levels above
its own zoom and the style zoom, as `view.VisibleTileCoverAt` selects it. `Zoom`
still evaluates the style. Pixel widths, pattern sizes and symbol spacing are
converted to tile units at `Zoom` plus `Coarser`, the zoom the tile is drawn at.

`Prepare` accepts arbitrary bounded MVT input and application-owned compiled style
layers. It reuses the existing MVT decoder, Earcut/line geometry, layer visibility
and symbol-candidate algorithms. Unsupported style kinds retain compiler's existing
skip behavior; this isn't a new MapLibre style implementation.

The prepared object owns reusable primitives and evaluated candidates. It drops
source features and style maps. `TextRequests` yields original candidate indexes
with text, exact font-stack identity and layout options. A loader can inspect code
points to request any supported glyph range; the library has no range-0 assumption.
`Limits()` returns copied MVT degradation summaries.

Build can run again when fonts or sprites become available without decoding or
tessellating the tile again. It reuses text completeness, metric layout, retained
atlas selection and mesh preparation. Font maps can merge decoded ranges. Asset
maps/pixels must be immutable; callbacks must be synchronous and do no I/O. Prepared
objects are immutable and support concurrent Builds if callbacks are safe, but the
caller still bounds concurrent jobs and their memory.

`Prepared.BuildOwned(assets, maximumTextureBytes)` is the producer ownership variant.
It preserves Build's geometry, provenance, metrics and draw order, but copies sprite
RGBA into compact owned arrays. Glyph atlas RGBA is already owned and is not copied
again. Aggregate output RGBA is checked before sprite copies against the supplied
positive ceiling (at most 1 GiB). Errors remain atomic. Owned fragments can outlive
and release the supplied asset maps/callbacks and hidden backing behind subimages;
candidate strings still follow the style/source lifetime contract. Ordinary Build
retains its immutable sprite-borrow contract.

Every potentially drawable candidate is packed **before camera-dependent
placement**. `compiler.FragmentBuilder` emits layer/candidate/part metadata without
cross-boundary draw merging and preserves exact pattern periods. All symbol passes
keep the existing icon/halo/fill order. Set.Select can then change accepted labels
without rebuilding geometry. This retains unselected candidate geometry and can
increase draw count; selected-run coalescing is not implemented here.

Build returns `BuildResult{Fragment, MissingFonts, Limits}`. SDF-ineligible or
incomplete text reports its font as missing. Metric-ready text with incomplete atlas
coverage keeps its collision bounds but has no text draw records. Non-SDF fallback
readiness is an explicit optional predicate; it does not draw native fallback.
Passing `glyph.LegacyFallbackEligible` preserves the fixed fixture's policy.
Sprite metadata controls collision readiness separately from prepared image lookup.

All Prepare/Build errors return nil output, including errors after earlier layers
or packing calls. A valid empty tile succeeds with an empty scene. Repeated asset
builds own independent output metadata/geometry and converted glyph RGBA; sprite
pixels remain immutable borrows. Font maps and layout scratch are not retained by
the built fragment, except as below with `ResidentGeometry`. Style zoom, visibility and paint are frozen at Prepare; prepare
again when the producer's style-zoom/epoch changes.

`Decode(data, indexed)` returns the decoded `Source`: features with triangulated
fills, which depend on neither style nor style zoom. `PrepareSource` prepares it
with the same output as `Prepare`, so preparing a tile again at a new style zoom
skips decoding and Earcut, about 60% of a Liberty preparation. `Prepare` is
`Decode` plus `PrepareSource`. A source is immutable and may back concurrent
preparations; its `Indexed` must match the options'.

`PrepareOptions.ResidentGeometry` keeps zoom-independent geometry byte-identical
across those preparations. The fragment then has up to two meshes with fixed local
IDs: `compiler.StableMesh` holds fills, patterns and width-independent extruded
lines, and `compiler.DynamicMesh` holds dashed or offset lines and symbols. Line
widths travel as `Material.OffsetScale` on draws. After `Set.Apply`, the Store's
byte-identical comparison keeps the stable mesh's revision, so a style-zoom change
uploads only the dynamic mesh and new draws. On the captured Madrid cover the
stable mesh is 77% of mesh bytes and identical in every tile across steps from one
to eight sixteenths. Each tile contributes two mesh resources instead of one, so
initial coverage needs more upload operations. Backends must scale map-aligned
vertex offsets by `OffsetScale`; the QRhi adapter does. The default is off and
preserves the single-mesh output exactly.

`PrepareSourceReusing` goes further for the stable mesh, which the Store keeps
anyway: given the `StableBase` of a fragment built from the same `Source` (named by a
per-decode ID, so the base retains no source), the same layer storage and the same
options apart from `Zoom`, it evaluates the style and borrows that fragment's
`StableMesh` when every stable batch comes out the same (see the compiler's
"Borrowing the stable mesh"). The new fragment shares the old buffers and
`BuildResult.Borrowed` reports it. A different batch prepares in full; a build that
finds a pattern sprite newly present or missing prepares and builds in full.
Output is identical to `PrepareSource` either way. Every sixteenth step of the
pinned Liberty tile from 8.5 to 9.44, at Coarser 0 and 1, borrows.

Lines that the style hides at the preparation's zoom but shows at another style
zoom the tile is drawn at (`view.TileStyleZooms`) pack into `StableMesh` anyway,
undrawn, so preparations on both sides of the threshold borrow. On real Liberty
tiles, every quarter and sixteenth step of a z14 tile from 14 to 15 borrows, and
z12 and z13 tiles fall back only where layers start at the next level, or where a
gap width turns a line into offset lines. Stable meshes are 7-15% larger.

A fragment built with `ResidentGeometry` also keeps its text when its glyph atlas
holds every glyph: layouts by request, with their meshes, and the atlas. Layouts
keep the IDs of the glyphs they draw rather than positioned glyphs. A build from
`PrepareSourceReusing` with the same fonts map lays out only the text the base's
build didn't. With the same glyphs it keeps the atlas and the meshes; otherwise it
moves the meshes to a new atlas. Text depends on neither the source nor the
layers, so this holds even when the stable mesh can't be borrowed. On real Liberty
tiles at z14, quarter style zoom steps build 31% faster, and fragments charge 21%
more bytes.

A preparation from `PrepareSourceReusing` also takes the label candidates of a
symbol layer from the base's where `placement.NewRezoom` allows, if the base kept
all of them. It then reads none of the layer's features: in Liberty, that holds for
every layer not placed along lines. On real Liberty tiles, quarter zoom steps of z14
tiles take 17% less time; at z12 and z13 few labels are placed at points.

`PrepareOptions.ResidentSymbols` does the same for icons and text. Quads are packed
at a base size in `compiler.SymbolMesh` (local ID 3) and the evaluated icon or text
size travels as `Material.OffsetScale`. Candidates, text bounds and placement
metrics are those of the default output, so collision is unchanged. Labels spaced
along lines move at every style zoom, so they pack with the zoom-dependent
geometry (`compiler.DynamicMesh` with `ResidentGeometry`). The symbol mesh stays
byte-identical while the other labels' layout does: a changed text, anchor, atlas
or em-relative option replaces it, and only it. The option is independent of
`ResidentGeometry`, off by default, and adds a third mesh resource to tiles that
have all three kinds of geometry.

With both options, a build from `PrepareSourceReusing` borrows its base's symbol
mesh when every label in it packs the same quads (see the compiler's "Borrowing
the symbol mesh"), even when the stable mesh can't be borrowed: it neither packs
those labels nor uploads them. On real Liberty tiles at z14, 71% of quarter zoom
steps borrow it, those that keep the glyph atlas, and steps take 12% less time.
Fragments keep about 1.4% more bytes.

`PrepareOptions.ResidentDashes` removes that third resource for the common case.
Butt-capped, unoffset dashed lines with at most four dash entries are packed as one
width-independent quad per path segment, with the distance along the path in vertex
`U`, and drawn with `scene.Dashed` materials that carry the width and the pattern.
With `ResidentGeometry` they join the stable mesh. On the captured Madrid cover all
dashed lines qualify: with the three options a tile is two mesh resources, 17 to 20
of 20 tiles publish a sixteenth step as draws with no upload, and the step across
zoom 10 uploads the 20 symbol meshes. The backend must implement `scene.Dashed`;
the QRhi adapter does. The default is off.

`PrepareOptions.CompactVertices` packs fills and patterns as `scene.PositionVertex`
and extruded lines as `scene.OffsetVertex`, in sections of the same meshes. They
lose only attributes that are zero, so the output is the same and a dense tile
uploads about a fifth less. Draws name their section in `scene.Draw.Layout`, which
the backend must implement; the QRhi adapter does. The default is off.

`PrepareOptions.PackedVertices` packs fills, patterns, extruded and dashed lines
in the int16 sections of `scene.PackedPositionLayout`, `PackedOffsetLayout` and
`PackedDashedLayout`: half the vertex bytes. Positions on the MVT grid (1/16 unit
at extent 4096) are exact, baked line outlines are rounded to 1/32 unit and
extruded directions to 1/4096; a primitive with a coordinate beyond ±1024 units
keeps float vertices. Stable-mesh reuse works the same. The backend must
implement the packed layouts; the QRhi adapter does where the GPU has integer
vertex attributes. The default is off.

`PrepareOptions.PackedSymbols` packs icon and text quads in
`scene.PackedSymbolLayout`, half the vertex bytes: anchors within 1/128 tile unit
(a pixel only at 128 pixels per unit, deep overzoom), pixel offsets within 1/64
pixel and texture coordinates within 1/131070 of the atlas. A label outside the
packed range keeps float vertices. The backend must implement the packed
layouts; the QRhi adapter does. The default is off.

`PrepareOptions.ShortIndices` packs uint16 indices, half the index bytes, in
segments of at most 65,536 vertices of a section: a draw names the vertex its
indices count from in `scene.Draw.Base`, and a primitive that spans segments is
drawn in several draws. Triangles are unchanged, so the output is the same. Over
the 82-tile Madrid corpus at the trace's zoom it copied 70 of 10.3 million
vertices and added 27 of 42,050 draws. It needs `Indexed`. The backend must
implement `scene.Mesh.ShortIndices` and `Draw.Base`; the QRhi adapter does. The
default is off.

### Preparation bounds

- MVT bytes retain the decoder's **2 MiB** limit and feature/geometry/work limits.
- At most **1,024 compiled style layers**, with strictly increasing nonnegative
  Order values, matching style.Compile output. Style expression width, source strings
  and evaluation work retain the shared compiler's caller-owned input contract.
- Tile source zoom is 0–14 and evaluated zoom is finite in 0–20.
- `TriangleLimit` lowers the existing 2,000,000 aggregate base-triangle ceiling.
  `CandidateLimit` lowers the 10,000-candidate ceiling shared across symbol layers.
  Past it, the largest layers lose candidates: each layer keeps its own up to a
  common cap, so a few labels of one layer keep their place against thousands of
  another's, which mostly collide anyway. A layer keeps the candidates placement
  accepts first: lowest sort keys, then input order. Layers are evaluated from the
  last, which placement accepts first, up to twice the limit. `Limits` names each
  layer that lost candidates.
- `ElementLimit` lowers the existing 36,780,000 packed-element ceiling;
  `DrawLimit` lowers the 65,536 provenance-record ceiling. Zero selects defaults.
  A finite style value that overflows float32 packed geometry fails atomically.
- Sprite/atlas/texture bounds remain those of the shared packer. **Successful Build
  does not guarantee Store or upload-budget admission.** Set/Planner still apply
  their aggregate byte/resource limits, and resources remain indivisible uploads.
  Choose lower compilation limits for the application's memory/upload policy.

Loading, retries, cancellation, cache/style epochs and scheduling remain caller work.
The headless [`producer`](../producer/README.md) now supplies one bounded owner of
that work with an injected transport and supplied immutable style/asset snapshots.

## Prepared fragment contract

Each tile has one `Fragment`:

- `Scene` contains immutable tile-local geometry, textures and draw records.
  Source transform slots are zero. Base draws must have a nonzero clip wholly
  inside the 256-unit tile square. Symbols may extend beyond tile boundaries.
- `Draws` has exactly one metadata entry per scene draw. `Layer` is the original
  style-layer order. `Part` identifies base geometry, an icon, or text.
- Icon/text entries refer to an index in `Symbols`, with matching layer order.
  Text entries cover SDF halos and fills; icon entries use image material.
  **A coalesced draw cannot cross a layer or candidate boundary.** The upstream
  packer must preserve or split those ranges. This metadata cannot be recovered
  reliably from an already flattened fixture.
- Pattern entries retain the **original float64 tile-local period** in
  `PatternPeriod`. Its float32 conversion must match `Material.PatternSize`.
  Composition recomputes phase for each tile/wrap with `view.PatternPhase`, then
  packs it to float32. Reconstructing the period from rounded material values
  would change phase, especially across world copies.
- `Symbols` contains evaluated `placement.Symbol` values and prepared readiness
  and metric snapshots. Text readiness is explicit. Bounds and sprite metrics
  are values, so Apply copies them with the candidate metadata.

Candidates follow compiler/placement's bounded evaluated-input contract. This
isn't another parser for arbitrary style expressions, source features or fonts.
Source strings are immutable borrows. Producers own shaping, native fallback,
asset readiness and consistent style epochs across tile updates.

`Apply` copies scene, draw and symbol metadata. It borrows vertex/index/RGBA
payloads through the lifetime of the Set **and every referencing snapshot**.
Changes are atomic: invalid metadata or a Store failure publishes nothing and
consumes no resource IDs. Surviving local IDs keep their global IDs on replacement;
a resource keeps its revision when its payload is byte-identical and takes a new
one otherwise, so glyph atlases and sprite textures survive a sixteenth-zoom
recompile while re-extruded geometry does not. `ReusedVersions` counts kept
revisions. Removal and re-addition get fresh IDs. A nil Fragment removes a tile; a
nonnil empty scene means a successfully prepared blank tile.

## Coverage and native publication

`Select` reuses `view.SelectCover`, extracted from the production scheduler:

1. Fully ready **requested siblings** replace their parent together. A request
   need not include all four children.
2. Complete, equally detailed or finer previous coverage wins over a coarser
   parent. This retains children during zoom-out while a new coarse tile loads.
3. Otherwise prefer a ready immediate parent, then complete previous coverage.
4. If neither is available, use ready targets and partial previous descendants
   rather than leaving the whole region blank.

Output canonical tiles never overlap. Grouping preserves first-seen sibling-group
order and target order within each group. Continuity chooses the nearest eligible
ancestor or a complete nonoverlapping descendant cover, including mixed depths.
Fallback counts describe selected fallback tiles, not missing target count.

Set readiness means **CPU-prepared**, not GPU-resident. The Worker still keeps old
Current selected until every resource of the replacement snapshot is acknowledged.
`Select` takes previous coverage explicitly and never promotes its last generated
target into continuity. Keep required continuity fragments in the Set until the
replacement is acknowledged. Previously returned snapshots remain valid even if
their tile is removed from the Set.

## Ordering, wraps and placement

World copies come from `view.WorldWraps` for the normalized camera. Transform slots
are emitted in selected-tile order, then wrap order. Every slot retains its exact
`scene.TileSpace`; `Snapshot.Frame` uses the shared projection math.

Draw order is **ascending layer, selected tile, wrap, source draw**. Sorting is
stable. Prepared per-tile icon/halo/fill pass order is preserved, not reconstructed.
Clips and materials survive composition except for the explicitly instanced pattern
phase. Geometry and pixels aren't copied. Wraps share the tile's retained resource
versions. Store snapshots include all resources of a fragment when at least one
of its draw records is selected, even if some symbol draws are rejected.

Placement reuses `placement.ProjectSymbol` and `SelectSymbols`. Collection is
tile/wrap/**reverse-candidate** order; priority is descending layer and ascending
sort key, with stable ties. A `SymbolKey` identifies canonical tile, wrap and
candidate index. Accepted text filters both halo and fill records; accepted icons
filter icon records independently, following the existing optional/overlap rules.

Metric-ready text may reserve collision space without drawable glyph records.
This preserves the existing distinction between metric and atlas readiness. The
compositor does not silently invent a new text-fallback or eligibility policy.

When coverage, wraps, fallback count and acceptance are unchanged since the last
Apply, Select returns the **same snapshot pointer**. The consumer can update only
frame transforms without re-running upload planning. Select still performs bounded
placement work; it is not a zero-work camera tick. Frame alone does not recompute
placement. The producer decides when placement needs refreshing.

Any accepted nonempty Apply invalidates the latest selection cache, including an
update to an unselected tile. Unchanged resource versions remain reusable by the
Planner. Fine-grained dirty-region caching and shared cross-tile atlases are later
optimizations.

## Bounds and errors

- The retained Store's default/max limits apply: 128 tiles, 4,096 meshes, 4,096
  textures, 65,536 draws and 512 MiB of logical resource payload. `New` accepts
  lower `retained.Limits` values. Apply permits twice the tile limit in changes,
  allowing full-capacity remove-and-replace transactions.
- Canonical tile source zoom is 0–14, matching the current map policy. Target and
  previous lists each contain at most 128 tiles. Targets are unique at one source
  zoom; previous tiles must not overlap. `VisibleTileCover` normally produces at
  most 64 requested tiles.
- Each fragment has at most 10,000 candidates. Incoming updates and final retained
  storage each have at most 100,000 candidates. Incoming draw metadata is bounded
  before validation/copying; Store separately bounds resources and final storage.
- Instanced source draws must fit the Store draw limit **before** collision
  filtering. Instanced candidate references must fit 100,000 before projection.
  World copies remain capped by the shared wrap policy.
- Viewport dimensions must be finite and positive, at most 1,048,576 logical pixels
  per axis. Collision work retains its 1,000,000-operation default ceiling; the
  final Select argument may lower it. Camera position/zoom/bearing are normalized
  with the existing view policy.
- Errors return nil selection and preserve the current cache. Store and placement
  errors propagate. Old caller-held snapshots survive every failure and update.

Count limits bound metadata and work, not arbitrary caller-held snapshots, string
payloads, native driver overhead or total concurrently prepared input. Resource
byte limits retain Store/Planner's logical accounting. Bound producer jobs and old
snapshot lifetimes separately. Neither Set nor Store may be copied or used
concurrently; published snapshots and everything reachable from them are immutable.

`Prepared`, `Source`, `Fragment` and `Snapshot` expose `RetainedBytes` logical CPU charges:
backing-array capacities, value metadata and string lengths, with shared storage
counted repeatedly. Allocator/map overhead and hidden borrowed backing are separate
producer obligations. `SelectBounded` limits that snapshot charge before caching or
publication, preserving the prior cache on rejection. Composition scratch retains
the existing resource/instance bounds. `Fragment.SetCopyBytes(tile)` charges only
Set/Store's additional metadata: geometry, indices, pixels and candidate string
backing are borrowed, not copied. Set metadata copies have exact-length capacity.
The producer uses owned textures, charges retained style profiles separately, and
keeps independent charges for every leased old snapshot.

## Verification and scope

```sh
WHEREAMI_VECTOR_TILE_FIXTURE=/path/to/pinned.pbf \
  CGO_ENABLED=0 go test -cover ./pkg/vecmap/tiles ./pkg/vecmap/view
CGO_ENABLED=0 GOARCH=386 go test ./pkg/vecmap/tiles ./pkg/vecmap/view
GOAMD64=v1 go test -race ./pkg/vecmap/tiles ./pkg/vecmap/view
CGO_ENABLED=0 go test ./pkg/vecmap/tiles -run '^$' \
  -fuzz '^FuzzTileComposition$' -fuzztime=20s
```

Checkpoint **9g4n**: tiles coverage is **98.8%**. The uncovered statements propagate
defensive Store.Snapshot failures after successful metadata validation. New shared
coverage-selection helpers have **100%** coverage. Tests cover fallback refinement,
explicit continuity, ordering, wrap phase, cross-tile priority, text/icon readiness,
immutable borrows, rollback, identity, camera-only reuse and Worker publication.
The fuzz run completed **68,283 executions** in its configured 20 seconds.

The pinned test composes the real fixture's solid base draws using explicit
source-order metadata. It checks payload sharing and revision isolation, not
generic compilation or label parity: the old fixture lacks the required provenance.

Basic/threaded native viewer tests on Vulkan and OpenGL verify a red parent stays
visible while only one child is prepared and while the first of two child uploads
is pending. Both children then appear together with their own transforms and no
batch failure. OpenGL also passes at 2× scale under the race detector. Production
scheduler regressions pass through the extracted shared selection policy.

The subsequent **re90** checkpoint supplies the generic compiler above. Its tests
compare selected rendering against the original Madrid fixture in both topologies
with complete, partial and missing fonts: exact ordered vertex bits, material/clip
values, texture contents and label counts match after ignoring resource IDs,
unselected buffer contents and provenance-induced draw splits. Tests also cover
Unicode font maps, asset refresh, missing sprites, partial atlases, overflow,
degradation summaries, concurrent Builds and atomic failures.

Compiler coverage is **100%**; tiles coverage remains **98.8%**. The new remaining
uncovered branch forwards the text-request-limit error after Prepare has already
bounded candidate count. The existing defensive Store.Snapshot forwarding remains.
Prepared-tile fuzzing completed **622,712 executions** in its configured 20 seconds.

`vecmap-fixture -retained` produces captures through Prepare/Build/Set while retaining
the command's pinned input checks. Full-font expanded/direct Vulkan PNGs equal the
old references byte-for-byte; a direct OpenGL 2× capture also equals its ordinary
fixture capture. The retained captures use 150 draws and retain more vertices than
the 45-draw fixture because they preserve candidate boundaries and unselected data.

The subsequent **c801** checkpoint adds bounded headless loading and live producer
scheduling in [`producer`](../producer/README.md). Its deterministic loaders exercise
arrivals, cancellation, refresh and leased snapshot publication through the existing
Worker contract. **hxzf** subsequently connects its leased targets and shared HTTP
transport to the opt-in live viewer. These checkpoints add no new GPU
completion mechanism and make no MapLibre performance or general visual-parity claim.
