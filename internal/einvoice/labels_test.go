package einvoice

import (
	"maps"
	"reflect"
	"slices"
	"testing"
)

func TestLanguagesHaveTheSameTexts(t *testing.T) {
	t.Parallel()
	de, en := reflect.ValueOf(*languages["de"]), reflect.ValueOf(*languages["en"])
	for i := range de.NumField() {
		name := de.Type().Field(i).Name
		switch d := de.Field(i).Interface().(type) {
		case string:
			if d == "" || en.Field(i).String() == "" {
				t.Errorf("%s is missing", name)
			}
		case map[string]string:
			e := en.Field(i).Interface().(map[string]string)
			if !slices.Equal(slices.Sorted(maps.Keys(d)), slices.Sorted(maps.Keys(e))) {
				t.Errorf("%s has different keys", name)
			}
		}
	}
}
