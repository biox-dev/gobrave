package analysisform

import (
	"reflect"
	"testing"
)

func TestWrapFileSelectPort(t *testing.T) {
	record1 := map[string]interface{}{"path": "/data/a.fna", "file_name": "a.fna"}
	record2 := map[string]interface{}{"path": "/data/b.fna", "file_name": "b.fna"}

	t.Run("multiple wraps every record under port", func(t *testing.T) {
		formItem := map[string]interface{}{"port_name": "genome", "multiple": true}
		got := wrapFileSelectPort(formItem, []interface{}{record1, record2})
		want := []interface{}{
			map[string]interface{}{"genome": record1},
			map[string]interface{}{"genome": record2},
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("wrapFileSelectPort = %#v, want %#v", got, want)
		}
	})

	t.Run("multiple with single record still yields a list", func(t *testing.T) {
		formItem := map[string]interface{}{"port_name": "genome", "multiple": true}
		got := wrapFileSelectPort(formItem, record1)
		want := []interface{}{map[string]interface{}{"genome": record1}}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("wrapFileSelectPort = %#v, want %#v", got, want)
		}
	})

	t.Run("single wraps under port", func(t *testing.T) {
		formItem := map[string]interface{}{"port_name": "db", "multiple": false}
		got := wrapFileSelectPort(formItem, record1)
		want := map[string]interface{}{"db": record1}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("wrapFileSelectPort = %#v, want %#v", got, want)
		}
	})

	t.Run("no port_name keeps original shape", func(t *testing.T) {
		got := wrapFileSelectPort(map[string]interface{}{}, []interface{}{record1})
		if !reflect.DeepEqual(got, []interface{}{record1}) {
			t.Fatalf("wrapFileSelectPort = %#v", got)
		}
	})
}
