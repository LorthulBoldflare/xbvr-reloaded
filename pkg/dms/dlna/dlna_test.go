package dlna

import (
	"context"
	"testing"
)

func TestContentFeaturesString(t *testing.T) {
	a := ContentFeatures{
		Transcoded:      true,
		SupportTimeSeek: true,
	}.String(context.Background())
	e := "DLNA.ORG_OP=10;DLNA.ORG_CI=1"
	if e != a {
		t.Fatal(a)
	}
}
