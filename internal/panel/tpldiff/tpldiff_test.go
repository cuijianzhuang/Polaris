package tpldiff

import (
	"fmt"
	"strings"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/model"
)

func TestTemplateFieldOverridesAndRedaction(t *testing.T) {
	old := model.ProtocolSpec{Type: model.ProtoVLESS, Decryption: "old-secret"}
	want := old
	want.Decryption, want.VisionUDP443 = "new-secret", true
	var merged model.ProtocolSpec
	fields, kept, details := MergeGroup("protocol", old, want, &merged, map[string]bool{"protocol": true}, nil)
	if len(fields) != 0 || len(kept) != 2 || merged.Decryption != "old-secret" {
		t.Fatal("legacy group override was lost")
	}
	if strings.Contains(fmt.Sprint(details), "secret") {
		t.Fatal("secret appears in field values")
	}
	fields, _, _ = MergeGroup("protocol", old, want, &merged, nil, map[string]bool{"protocol.visionUDP443": true})
	if len(fields) != 1 || !merged.VisionUDP443 || merged.Decryption != "old-secret" {
		t.Fatal("partial field selection failed")
	}
}
