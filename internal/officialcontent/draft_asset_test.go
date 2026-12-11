package officialcontent

import (
	"bytes"
	"errors"
	"image"
	"image/png"
	"testing"
)

func TestDraftAssetValidatesRasterContents(t *testing.T) {
	var valid bytes.Buffer
	if err := png.Encode(&valid, image.NewRGBA(image.Rect(0, 0, 2, 3))); err != nil {
		t.Fatal(err)
	}
	if typ, err := draftAssetType(valid.Bytes()); err != nil || typ != "image/png" {
		t.Fatalf("valid PNG type=%q err=%v", typ, err)
	}
	for _, data := range [][]byte{
		[]byte("<svg xmlns='http://www.w3.org/2000/svg'></svg>"),
		valid.Bytes()[:35], // PNG header with no image data.
		make([]byte, MaxDraftAssetBytes+1),
	} {
		if _, err := draftAssetType(data); !errors.As(err, new(InputError)) {
			t.Fatalf("accepted invalid raster (size %d): %v", len(data), err)
		}
	}
}
