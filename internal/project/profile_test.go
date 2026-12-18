package project

import (
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"testing"
)

func TestParseProfileUpdate(t *testing.T) {
	for _, raw := range []string{
		`{}`, `{"version":1}`, `{"brand_tone":"a"}`, `{"version":"1","positioning":"a"}`,
		`{"version":0,"positioning":"a"}`, `{"version":1.1,"positioning":"a"}`,
		`{"version":1,"positioning":"a","name":"bad"}`, `{"version":1,"brand_tone":null}`,
		`{"version":1,"precautions":42}`, `{"version":1,"brand_tone":"` + strings.Repeat("🌲", 4001) + `"}`,
	} {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal([]byte(raw), &fields); err != nil {
			t.Fatal(err)
		}
		if _, _, err := ParseProfileUpdate(fields); !errors.Is(err, ErrInput) {
			t.Errorf("accepted invalid update %.80s", raw)
		}
	}
	long := strings.Repeat("🌲", 4000)
	v, got, err := ParseProfileUpdate(map[string]json.RawMessage{"version": []byte("3"), "brand_tone": []byte(`"` + long + `"`), "precautions": []byte(`""`)})
	if err != nil || v != 3 || !maps.Equal(got, map[string]string{"brand_tone": long, "precautions": ""}) {
		t.Fatalf("version %d changes %v error %v", v, got, err)
	}
}
