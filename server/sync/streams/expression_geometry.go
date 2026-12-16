package streams

import (
	"encoding/hex"
	"fmt"

	"github.com/twpayne/go-geom"
	"github.com/twpayne/go-geom/encoding/ewkb"
	"github.com/twpayne/go-geom/encoding/geojson"
	"github.com/twpayne/go-geom/encoding/wkb"
	"github.com/twpayne/go-geom/encoding/wkbcommon"
	"github.com/twpayne/go-geom/encoding/wkt"
)

func init() {
	// Bound allocations from a malformed WKB element count.
	wkbcommon.MaxGeometryElements = [4]int{0, 1 << 20, 1 << 20, 1 << 20}
}

func expressionGeometry(value any) (geom.T, error) {
	var data []byte
	switch v := value.(type) {
	case string:
		decoded, err := hex.DecodeString(v)
		if err != nil {
			return nil, fmt.Errorf("%sinvalid geometry: %w", expressionErrorPrefix, err)
		}
		data = decoded
	case []byte:
		if v == nil {
			return nil, nil
		}
		data = v
	default:
		return nil, nil
	}
	geometry, ewkbError := ewkb.Unmarshal(data)
	if ewkbError == nil {
		return geometry, nil
	}
	geometry, err := wkb.Unmarshal(data)
	if err != nil {
		return nil, fmt.Errorf("%sinvalid geometry: %w", expressionErrorPrefix, ewkbError)
	}
	return geometry, nil
}

func geometryOrdinate(v any, index int) (any, error) {
	g, err := expressionGeometry(v)
	point, ok := g.(*geom.Point)
	if err != nil || !ok || point.Empty() {
		return nil, err
	}
	return point.FlatCoords()[index], nil
}

func geometryGeoJSON(value any) (any, error) {
	geometry, err := expressionGeometry(value)
	if err != nil || geometry == nil {
		return nil, err
	}
	data, err := geojson.Marshal(geometry)
	return string(data), err
}

func geometryText(value any) (any, error) {
	geometry, err := expressionGeometry(value)
	if err != nil || geometry == nil {
		return nil, err
	}
	return wkt.Marshal(geometry)
}
