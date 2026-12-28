package exactjson

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestUnmarshalKeepsNumbersThatAFloatWouldChange(t *testing.T) {
	type edit struct {
		Name    string
		Changes map[string]any
		Raw     json.RawMessage
		Count   int64
	}
	var got struct {
		Edits []edit
		Any   any
	}
	in := `{"Edits":[{"Name":"a","Count":9007199254740993,"Raw":{"x":1.50},"Changes":{"small":12.5,"tiny":1e-400,"padded":100.000000000000000,
		"int":3,"amount":1234567890123456.78,"long":9007199254740993,"nested":{"list":[1,99999999999999.99,"text",null,true]}}}],"Any":1e400}`
	if err := Unmarshal([]byte(in), &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"small": 12.5, "tiny": json.Number("1e-400"), "padded": 100.0, "int": 3.0, "amount": json.Number("1234567890123456.78"), "long": json.Number("9007199254740993"),
		"nested": map[string]any{"list": []any{1.0, json.Number("99999999999999.99"), "text", nil, true}}}
	if !reflect.DeepEqual(got.Edits[0].Changes, want) {
		t.Errorf("changes = %#v\nwant %#v", got.Edits[0].Changes, want)
	}
	if got.Edits[0].Count != 9007199254740993 || string(got.Edits[0].Raw) != `{"x":1.50}` || got.Any != json.Number("1e400") {
		t.Errorf("got %+v", got)
	}
}

func TestUnmarshalRefusesWhatEncodingJSONRefuses(t *testing.T) {
	for _, in := range []string{``, `{`, `{} {}`, `[1,]`} {
		var got, std any
		if err := Unmarshal([]byte(in), &got); err == nil || json.Unmarshal([]byte(in), &std) == nil {
			t.Errorf("Unmarshal(%q) = %v, %v; want an error", in, got, err)
		}
	}
}
