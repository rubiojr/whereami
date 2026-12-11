package placement

import (
	"errors"
	"math"
	"reflect"
	"strings"

	"github.com/rubiojr/whereami/pkg/vecmap/geometry"
	"github.com/rubiojr/whereami/pkg/vecmap/mvt"
	"github.com/rubiojr/whereami/pkg/vecmap/style"
)

const MaxSymbols = 10_000

var ErrSymbolLimit = errors.New("symbol candidate limit exceeded")

// Symbol is evaluated text/icon paint at one anchor, before glyph layout or
// collision. Strings may borrow immutable style/feature data; all other fields
// are values. It has no toolkit handles, property maps or native font objects.
type Symbol struct {
	Order               int
	LayerID             string
	Anchor              geometry.Point
	LineAngle           float64
	IconLineAngle       float64
	ViewportAligned     bool
	IconViewportAligned bool
	// Spaced marks line placement: anchors repeat along lines at
	// symbol-spacing, converted to tile units at the style zoom, so they move
	// whenever it changes.
	Spaced            bool
	SortKey           float64
	TextAllowsOverlap bool
	IconAllowsOverlap bool
	TextOptional      bool
	IconOptional      bool
	TextPadding       float64
	IconPadding       float64

	Text          string
	FontFamily    string
	FontStack     string
	TextSize      float64
	TextColor     style.Color
	HaloColor     style.Color
	HaloWidth     float64
	HaloBlur      float64
	LetterSpacing float64
	LineHeight    float64
	MaximumWidth  float64
	TextAnchor    string
	TextJustify   string
	TextOffset    geometry.Point
	TextRotate    float64

	IconName    string
	IconSize    float64
	IconColor   style.Color
	IconOpacity float64
	IconAnchor  string
	IconOffset  geometry.Point
	IconRotate  float64
}

// SymbolOptions supplies tile/source zoom, evaluated style zoom and remaining
// capacity shared across the caller's tile layers. Limit is capped at MaxSymbols.
// Coarser is the number of zoom levels the style zoom lies below the zoom the
// tile is drawn at; spacing follows the drawn zoom.
type SymbolOptions struct {
	SourceZoom uint32
	Zoom       float64
	Limit      int
	Coarser    int
}

// PrepareSymbols emits candidates in feature/anchor order for one already-selected
// symbol layer. Caller selection owns zoom visibility, hidden state and layer type.
// It reuses the existing filter, text, font, paint and alignment behavior.
//
// The sink runs synchronously. Errors stop emission but do not undo earlier sink
// calls, preserving legacy partial-budget behavior. Limit exhaustion occurs only
// when another candidate would be emitted. Use remaining capacity across layers;
// the function neither stores an output slice nor owns logging/cache/I/O policy.
// Inputs are immutable bounded MVT features and application-owned style values.
func PrepareSymbols(features mvt.Features, layer style.CompiledLayer, options SymbolOptions, emit func(Symbol) error) error {
	if emit == nil {
		return errors.New("symbol sink is nil")
	}
	if options.Limit < 0 {
		return ErrSymbolLimit
	}
	remaining := min(options.Limit, MaxSymbols)
	count := 0
	if features != nil {
		count = features.Len()
	}
	var feature mvt.Feature
	symbol := new(Symbol) // one for the layer: the fields' indirect calls would move each to the heap
	for i := range count {
		features.At(i, &feature)
		context := style.Context{Zoom: options.Zoom, GeometryType: feature.GeometryType, Properties: feature.Properties}
		if !layer.Matches(context) {
			continue
		}
		text := ExpandTokens(layer.StringValue("text-field", context, ""), feature.Properties)
		switch layer.StringValue("text-transform", context, "none") {
		case "uppercase":
			text = strings.ToUpper(text)
		case "lowercase":
			text = strings.ToLower(text)
		}
		text = BoundedText(NormalizeText(text))
		iconName := ExpandTokens(layer.StringValue("icon-image", context, ""), feature.Properties)
		if text == "" && iconName == "" {
			continue
		}
		mode := layer.StringValue("symbol-placement", context, "point")
		spacing := SymbolSpacing(layer.NumberValue("symbol-spacing", context, 250), options.SourceZoom, options.Zoom+float64(options.Coarser))
		fontFamily, fontStack := layer.FontStack(context)
		for _, anchor := range FeatureAnchors(feature, mode, spacing) {
			if remaining == 0 {
				return ErrSymbolLimit
			}
			evaluateSymbol(symbol, layer, context, anchor, mode, text, iconName, fontFamily, fontStack)
			if err := emit(*symbol); err != nil {
				return err
			}
			remaining--
		}
	}
	return nil
}

// A Rezoom turns the candidates PrepareSymbols emits for a layer at one zoom
// into those it emits at another, without the features; see NewRezoom.
type Rezoom struct {
	changed  []symbolField
	template *Symbol // a pointer, as the fields' indirect calls would move a copy to the heap
}

// NewRezoom returns how to turn the candidates PrepareSymbols emits for layer
// at zoom from into those it emits at zoom to, if it can tell without the
// features: the layer doesn't place along lines, its filter doesn't read the
// zoom, no value of a candidate reads both the zoom and features, and the
// properties that choose candidates, their text, fonts and angles evaluate the
// same at both zooms.
func NewRezoom(layer style.CompiledLayer, from, to float64) (Rezoom, bool) {
	if zoom, _ := style.Reads(layer.Filter); zoom {
		return Rezoom{}, false
	}
	was, now := style.Context{Zoom: from}, style.Context{Zoom: to}
	for _, name := range choosing {
		if zoom, feature := reads(layer, name); zoom && (feature || !sameValue(layer, name, was, now)) {
			return Rezoom{}, false
		}
	}
	mode := layer.StringValue("symbol-placement", now, "point")
	if _, feature := reads(layer, "symbol-placement"); feature || mode == "line" {
		return Rezoom{}, false
	}
	r := Rezoom{template: new(Symbol)}
	before, after := new(Symbol), new(Symbol)
	for _, field := range symbolFields {
		zoom, feature := false, false
		for _, name := range field.properties {
			z, f := reads(layer, name)
			zoom, feature = zoom || z, feature || f
		}
		if !zoom {
			continue
		}
		if feature {
			return Rezoom{}, false
		}
		*before, *after = Symbol{}, Symbol{}
		field.set(before, layer, was, mode)
		field.set(after, layer, now, mode)
		if *before != *after {
			field.copy(r.template, after)
			r.changed = append(r.changed, field)
		}
	}
	return r, true
}

// Apply turns candidate, which PrepareSymbols emitted at r's first zoom, into
// what it emits at the second.
func (r Rezoom) Apply(candidate *Symbol) {
	for _, field := range r.changed {
		field.copy(candidate, r.template)
	}
}

// reads reports what the named property of layer reads, as style.Reads.
func reads(layer style.CompiledLayer, name string) (zoom, feature bool) {
	value, exists := layer.Paint[name]
	if !exists {
		value = layer.Layout[name]
	}
	return style.Reads(value)
}

// sameValue reports whether the named property of layer evaluates the same
// in both contexts.
func sameValue(layer style.CompiledLayer, name string, a, b style.Context) bool {
	first, firstOK := layer.Value(name, a)
	second, secondOK := layer.Value(name, b)
	return firstOK == secondOK && reflect.DeepEqual(first, second)
}

// SymbolSpacing converts screen-pixel spacing to source-tile units at the zoom
// the tile is drawn at, which is the style zoom unless tiles are drawn coarser.
func SymbolSpacing(screenPixels float64, sourceZoom uint32, drawnZoom float64) float64 {
	return screenPixels * math.Exp2(float64(sourceZoom)-drawnZoom)
}

// evaluateSymbol sets every field of candidate.
func evaluateSymbol(candidate *Symbol, layer style.CompiledLayer, context style.Context, anchor Anchor, mode, text, iconName, family, stack string) {
	*candidate = Symbol{
		Order: layer.Order, LayerID: layer.ID, Anchor: anchor.Point,
		LineAngle: anchor.Angle, IconLineAngle: anchor.RawAngle, Spaced: mode == "line",
		Text: text, FontFamily: family, FontStack: stack, IconName: iconName,
	}
	for _, field := range symbolFields {
		field.set(candidate, layer, context, mode)
	}
	if !layer.BoolValue("text-keep-upright", context, true) {
		candidate.LineAngle = anchor.RawAngle
	}
	if layer.BoolValue("icon-keep-upright", context, false) {
		candidate.IconLineAngle = anchor.Angle
	}
}

// choosing are the properties that choose a layer's candidates and their
// anchors, text, fonts and angles, which PrepareSymbols evaluates apart from
// symbolFields.
var choosing = []string{"text-field", "text-transform", "icon-image", "text-font", "symbol-placement", "text-keep-upright", "icon-keep-upright"}

// A symbolField sets fields of a candidate from the properties it names,
// given the symbol placement.
type symbolField struct {
	properties []string
	set        func(candidate *Symbol, layer style.CompiledLayer, context style.Context, mode string)
	copy       func(to, from *Symbol)
}

// symbolFields are the fields of a candidate that its layer's paint and
// layout set, apart from those choosing sets.
var symbolFields = []symbolField{
	field(func(c *Symbol) *bool { return &c.ViewportAligned }, alignment("text-rotation-alignment")),
	field(func(c *Symbol) *bool { return &c.IconViewportAligned }, alignment("icon-rotation-alignment")),
	field(func(c *Symbol) *float64 { return &c.SortKey }, number("symbol-sort-key", 0)),
	field(func(c *Symbol) *bool { return &c.TextAllowsOverlap }, boolean("text-allow-overlap", false)),
	field(func(c *Symbol) *bool { return &c.IconAllowsOverlap }, boolean("icon-allow-overlap", false)),
	field(func(c *Symbol) *bool { return &c.TextOptional }, boolean("text-optional", false)),
	field(func(c *Symbol) *bool { return &c.IconOptional }, boolean("icon-optional", false)),
	field(func(c *Symbol) *float64 { return &c.TextPadding }, number("text-padding", 2)),
	field(func(c *Symbol) *float64 { return &c.IconPadding }, number("icon-padding", 2)),
	field(func(c *Symbol) *float64 { return &c.TextSize }, number("text-size", 16)),
	field(func(c *Symbol) *float64 { return &c.LetterSpacing }, number("text-letter-spacing", 0)),
	field(func(c *Symbol) *float64 { return &c.LineHeight }, number("text-line-height", 1.2)),
	field(func(c *Symbol) *float64 { return &c.MaximumWidth }, number("text-max-width", 10)),
	field(func(c *Symbol) *string { return &c.TextAnchor }, str("text-anchor", "center")),
	field(func(c *Symbol) *string { return &c.TextJustify }, str("text-justify", "auto")),
	field(func(c *Symbol) *geometry.Point { return &c.TextOffset }, point("text-offset")),
	field(func(c *Symbol) *float64 { return &c.TextRotate }, degrees("text-rotate")),
	field(func(c *Symbol) *float64 { return &c.IconSize }, number("icon-size", 1)),
	field(func(c *Symbol) *float64 { return &c.IconOpacity }, number("icon-opacity", 1)),
	field(func(c *Symbol) *string { return &c.IconAnchor }, str("icon-anchor", "center")),
	field(func(c *Symbol) *geometry.Point { return &c.IconOffset }, point("icon-offset")),
	field(func(c *Symbol) *float64 { return &c.IconRotate }, degrees("icon-rotate")),
	field(func(c *Symbol) *style.Color { return &c.TextColor }, evaluator[style.Color]{
		properties: []string{"text-color", "text-opacity"},
		evaluate: func(layer style.CompiledLayer, context style.Context, _ string) style.Color {
			color, _ := layer.ColorValue("text-color", context, style.Color{Alpha: 255})
			return style.ColorWithOpacity(color, layer.NumberValue("text-opacity", context, 1))
		},
	}),
	field(func(c *Symbol) *style.Color { return &c.HaloColor }, color("text-halo-color", style.Color{})),
	field(func(c *Symbol) *float64 { return &c.HaloWidth }, number("text-halo-width", 0)),
	field(func(c *Symbol) *float64 { return &c.HaloBlur }, number("text-halo-blur", 0)),
	field(func(c *Symbol) *style.Color { return &c.IconColor }, color("icon-color", style.Color{Alpha: 255})),
}

// An evaluator evaluates a value from the properties it names.
type evaluator[T any] struct {
	properties []string
	evaluate   func(layer style.CompiledLayer, context style.Context, mode string) T
}

// field is the symbolField that sets the field at points to from e.
func field[T any](at func(*Symbol) *T, e evaluator[T]) symbolField {
	return symbolField{
		properties: e.properties,
		set: func(candidate *Symbol, layer style.CompiledLayer, context style.Context, mode string) {
			*at(candidate) = e.evaluate(layer, context, mode)
		},
		copy: func(to, from *Symbol) { *at(to) = *at(from) },
	}
}

func number(name string, fallback float64) evaluator[float64] {
	return evaluator[float64]{[]string{name}, func(layer style.CompiledLayer, context style.Context, _ string) float64 {
		return layer.NumberValue(name, context, fallback)
	}}
}

func degrees(name string) evaluator[float64] {
	return evaluator[float64]{[]string{name}, func(layer style.CompiledLayer, context style.Context, _ string) float64 {
		return layer.NumberValue(name, context, 0) * math.Pi / 180
	}}
}

func boolean(name string, fallback bool) evaluator[bool] {
	return evaluator[bool]{[]string{name}, func(layer style.CompiledLayer, context style.Context, _ string) bool {
		return layer.BoolValue(name, context, fallback)
	}}
}

func str(name, fallback string) evaluator[string] {
	return evaluator[string]{[]string{name}, func(layer style.CompiledLayer, context style.Context, _ string) string {
		return layer.StringValue(name, context, fallback)
	}}
}

func point(name string) evaluator[geometry.Point] {
	return evaluator[geometry.Point]{[]string{name}, func(layer style.CompiledLayer, context style.Context, _ string) geometry.Point {
		return evaluatedPoint(layer, name, context)
	}}
}

func color(name string, fallback style.Color) evaluator[style.Color] {
	return evaluator[style.Color]{[]string{name}, func(layer style.CompiledLayer, context style.Context, _ string) style.Color {
		value, _ := layer.ColorValue(name, context, fallback)
		return value
	}}
}

// alignment is whether a candidate turns with the viewport: at points unless
// the named property says otherwise.
func alignment(name string) evaluator[bool] {
	return evaluator[bool]{[]string{name}, func(layer style.CompiledLayer, context style.Context, mode string) bool {
		switch layer.StringValue(name, context, "auto") {
		case "viewport":
			return true
		case "map":
			return false
		}
		return mode == "point"
	}}
}

func evaluatedPoint(layer style.CompiledLayer, name string, context style.Context) geometry.Point {
	values := layer.NumberArrayValue(name, context)
	if len(values) != 2 {
		return geometry.Point{}
	}
	return geometry.Point{X: values[0], Y: values[1]}
}
