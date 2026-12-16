package processors

import (
	"context"
	"strings"
	"testing"

	"github.com/ruslano69/tdtp-framework/pkg/core/packet"
)

func TestFieldMasker_StrictMissingField(t *testing.T) {
	schema := packet.Schema{Fields: []packet.Field{{Name: "phone", Type: "TEXT"}}}
	data := [][]string{{"+380500000001"}}
	masker := NewFieldMasker(map[string]MaskPattern{"phonne": MaskStars}).Strict()
	if _, err := masker.Process(context.Background(), data, schema); err == nil || !strings.Contains(err.Error(), "phonne") {
		t.Fatalf("want an error naming the missing field, got %v", err)
	}
}

func TestFieldMasker_InitialsHashBlank(t *testing.T) {
	t.Setenv("TDTP_MASK_SALT", "salt")
	schema := packet.Schema{Fields: []packet.Field{{Name: "a", Type: "TEXT"}, {Name: "b", Type: "TEXT"}, {Name: "c", Type: "TEXT"}}}
	masker := NewFieldMasker(map[string]MaskPattern{"a": MaskInitials, "b": MaskHash, "c": MaskBlank})
	data := [][]string{{"Тест Іван Петрович", "123", "x"}, {"Test Olga", "123", "y"}}
	got, err := masker.Process(context.Background(), data, schema)
	if err != nil {
		t.Fatal(err)
	}
	if got[0][0] != "Т*** І. П." || got[1][0] != "T*** O." {
		t.Fatalf("initials: %q %q", got[0][0], got[1][0])
	}
	if got[0][1] != got[1][1] || !strings.HasPrefix(got[0][1], "id-") {
		t.Fatalf("hash must be stable: %q %q", got[0][1], got[1][1])
	}
	if got[0][2] != "" {
		t.Fatalf("blank: %q", got[0][2])
	}
}
