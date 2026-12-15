package quickjs

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/go-quickjs/go-quickjs/internal/bytecode"
)

// diffFunc compares two function trees field by field and reports where they differ.
func diffFunc(a, b *bytecode.Function, path string, seen map[*bytecode.Function]bool, out *[]string) {
	if seen[a] {
		return
	}
	seen[a] = true
	va, vb := reflect.ValueOf(a).Elem(), reflect.ValueOf(b).Elem()
	for i := 0; i < va.NumField(); i++ {
		name := va.Type().Field(i).Name
		switch name {
		case "VMCode", "Script", "Reg", "Constants":
			continue
		}
		if !reflect.DeepEqual(va.Field(i).Interface(), vb.Field(i).Interface()) {
			*out = append(*out, fmt.Sprintf("%s.%s: %v vs %v", path, name, va.Field(i).Interface(), vb.Field(i).Interface()))
		}
	}
	ca, cb := a.RegCode(), b.RegCode()
	if (ca == nil) != (cb == nil) {
		*out = append(*out, path+": reg nil mismatch")
	} else if ca != nil {
		ra, rb := reflect.ValueOf(ca).Elem(), reflect.ValueOf(cb).Elem()
		for i := 0; i < ra.NumField(); i++ {
			name := ra.Type().Field(i).Name
			x, y := ra.Field(i), rb.Field(i)
			if x.Kind() == reflect.Slice && x.Len() == 0 && y.Len() == 0 {
				continue
			}
			if name == "Constants" {
				diffConsts(ca.Constants, cb.Constants, path+".reg", seen, out)
				continue
			}
			if !reflect.DeepEqual(x.Interface(), y.Interface()) {
				*out = append(*out, fmt.Sprintf("%s.reg.%s differs", path, name))
			}
		}
	}
	diffConsts(a.Constants, b.Constants, path, seen, out)
}

func diffConsts(a, b []bytecode.Constant, path string, seen map[*bytecode.Function]bool, out *[]string) {
	if len(a) != len(b) {
		*out = append(*out, fmt.Sprintf("%s consts len %d vs %d", path, len(a), len(b)))
		return
	}
	for i := range a {
		if a[i].Kind != b[i].Kind || a[i].Num != b[i].Num && a[i].Num == a[i].Num || a[i].Str != b[i].Str || a[i].Flags != b[i].Flags {
			*out = append(*out, fmt.Sprintf("%s const %d: %+v vs %+v", path, i, a[i], b[i]))
		}
		if a[i].Kind == bytecode.ConstFunction {
			diffFunc(a[i].Fn, b[i].Fn, fmt.Sprintf("%s/%d:%s", path, i, a[i].Fn.Name), seen, out)
		}
	}
}

func TestCodecDiffTool(t *testing.T) {
	// Serial: resets the process-wide module cache.
	for i, src := range codecModules[1:3] {
		ResetModuleCache()
		mc, err := compiledModule("<m>", "<m>", src, false, false)
		if err != nil {
			t.Fatal(err)
		}
		data, err := encodeModule("<m>", src, false, mc)
		if err != nil {
			t.Fatal(err)
		}
		dc, err := decodeModule("<m>", src, false, true, data)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		diffFunc(mc.shape.Body, dc.shape.Body, "body", map[*bytecode.Function]bool{}, &out)
		diffFunc(mc.shape.Init, dc.shape.Init, "init", map[*bytecode.Function]bool{}, &out)
		for _, l := range out {
			t.Errorf("module %d: %s", i+1, l)
		}
	}
}
