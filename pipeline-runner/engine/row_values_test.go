package engine

import (
	"encoding/json"
	"testing"
)

func TestQueriesReturnValuesByTheirType(t *testing.T) {
	const id = "9f1c2b3a-0000-4000-8000-00000000a001"
	eng := &Engine{Cfg: Config{MemoryLimit: "256MB", Threads: 2, TempBaseDir: t.TempDir()}, Iceberg: &stubIcebergBackend{
		branches: map[string]*DatasetPreviewResult{"main": {Columns: []string{"id", "code"}, Rows: []map[string]any{{"id": id, "code": "9F1C2B3A00004000800000000000A001"}}}},
	}}
	for sql, want := range map[string]string{
		`id FROM iceberg_source`:                       `"` + id + `"`,
		`code FROM iceberg_source`:                     `"9F1C2B3A00004000800000000000A001"`,
		`upper(id::VARCHAR)::UUID FROM iceberg_source`: `"` + id + `"`,
		`NULL::UUID`:                                   `null`,
		`[id, NULL] FROM iceberg_source`:               `["` + id + `",null]`,
		`NULL::UUID[]`:                                 `null`,
		`[[id]] FROM iceberg_source`:                   `[["` + id + `"]]`,
		`[id]::UUID[1] FROM iceberg_source`:            `["` + id + `"]`,
		`{'k': id, 'n': 1} FROM iceberg_source`:        `{"k":"` + id + `","n":1}`,
		`{'a "b", (c': [{'UUID': id}], '"': 'UUID', 'd': 1::DECIMAL(4,1)::VARCHAR} FROM iceberg_source`: `{"\"":"UUID","a \"b\", (c":[{"UUID":"` + id + `"}],"d":"1.0"}`,
		`MAP {'k': [id]} FROM iceberg_source`:      `{"k":["` + id + `"]}`,
		`union_value(k := id) FROM iceberg_source`: `{"value":"` + id + `","tag":"k"}`,
		`TIME '10:00'`:             `"10:00:00"`,
		`TIME '24:00:00'`:          `"24:00:00"`,
		`NULL::TIME`:               `null`,
		`'10:00:00.25+02'::TIMETZ`: `"10:00:00.25+02:00"`,
		`{'opens': [TIME '08:30:00.5'], 'price': 1.5::DECIMAL(4,1), 'on': DATE '2026-01-02'}`: `{"on":"2026-01-02T00:00:00Z","opens":["08:30:00.5"],"price":1.5}`,
		`[1.5::DECIMAL(4,1), NULL]`:                                    `[1.5,null]`,
		`MAP {DATE '2026-01-02': 1.5::DECIMAL(4,1)}`:                   `{"2026-01-02T00:00:00Z":1.5}`,
		`'{"a": [1, "x"]}'::JSON`:                                      `{"a":[1,"x"]}`,
		`{'j': '{"a": [1, "x"]}'::JSON}`:                               `{"j":{"a":[1,"x"]}}`,
		`NULL::STRUCT(id UUID)`:                                        `null`,
		`'abcdefghijklmnop'::BLOB`:                                     `"abcdefghijklmnop"`,
		`{'b': 'abcdefghijklmnop'::BLOB, 'k': id} FROM iceberg_source`: `{"b":"YWJjZGVmZ2hpamtsbW5vcA==","k":"` + id + `"}`,
	} {
		res, err := eng.QueryDataset(t.Context(), DatasetQueryRequest{Namespace: "ns", Dataset: "ids", Branch: "main", SQL: "SELECT " + sql})
		if err != nil {
			t.Errorf("%s: %v", sql, err)
			continue
		}
		if got, err := json.Marshal(res.Rows[0][0]); err != nil || string(got) != want {
			t.Errorf("%s = %s, %v; want %s", sql, got, err, want)
		}
	}
}
