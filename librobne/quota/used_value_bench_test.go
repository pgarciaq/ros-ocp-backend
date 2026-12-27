package quota

import (
	"encoding/json"
	"testing"
)

var (
	benchmarkUsedValue UsedValue
	benchmarkUsedJSON  []byte
)

func BenchmarkUsedValueJSON(b *testing.B) {
	known := KnownUsed(12345)
	unknown := UnknownUsed()
	knownJSON := []byte("12345")
	unknownJSON := []byte("null")

	b.Run("marshal_known", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			out, err := known.MarshalJSON()
			if err != nil {
				b.Fatal(err)
			}
			benchmarkUsedJSON = out
		}
	})
	b.Run("marshal_unknown", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			out, err := unknown.MarshalJSON()
			if err != nil {
				b.Fatal(err)
			}
			benchmarkUsedJSON = out
		}
	})
	b.Run("unmarshal_known", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			var u UsedValue
			if err := json.Unmarshal(knownJSON, &u); err != nil {
				b.Fatal(err)
			}
			benchmarkUsedValue = u
		}
	})
	b.Run("unmarshal_unknown", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			var u UsedValue
			if err := json.Unmarshal(unknownJSON, &u); err != nil {
				b.Fatal(err)
			}
			benchmarkUsedValue = u
		}
	})
}

func BenchmarkMergeUsed(b *testing.B) {
	low, high := KnownUsed(100), KnownUsed(200)
	unknown := UnknownUsed()

	b.Run("known_known", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			benchmarkUsedValue = MergeUsed(low, high)
		}
	})
	b.Run("known_unknown", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			benchmarkUsedValue = MergeUsed(low, unknown)
		}
	})
	b.Run("unknown_unknown", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			benchmarkUsedValue = MergeUsed(unknown, unknown)
		}
	})
}
