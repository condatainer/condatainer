package conda

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestPinAddReplaceAndRemove(t *testing.T) {
	path := t.TempDir() + "/conda-meta/pinned"
	if err := AddPin(path, "numpy ==2.1.0"); err != nil {
		t.Fatal(err)
	}
	if err := AddPin(path, "scipy 1.14.*"); err != nil {
		t.Fatal(err)
	}
	if err := AddPin(path, "numpy ==2.2.0"); err != nil {
		t.Fatal(err)
	}
	pins, err := ReadPins(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"numpy ==2.2.0", "scipy 1.14.*"}; !reflect.DeepEqual(pins, want) {
		t.Fatalf("pins = %v, want %v", pins, want)
	}
	if err := RemovePin(path, "numpy"); err != nil {
		t.Fatal(err)
	}
	pins, err = ReadPins(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"scipy 1.14.*"}; !reflect.DeepEqual(pins, want) {
		t.Fatalf("pins = %v, want %v", pins, want)
	}
}

func TestAPinChangeKeepsTheCommentsOfTheFile(t *testing.T) {
	path := t.TempDir() + "/pinned"
	if err := os.WriteFile(path, []byte("# numpy 2.3 breaks my script\nconda-forge::numpy ==2.1.0\n\n# scipy\nscipy 1.14.*\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := AddPin(path, "numpy ==2.2.0"); err != nil {
		t.Fatal(err)
	}
	if err := RemovePin(path, "scipy"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if want := "# numpy 2.3 breaks my script\nnumpy ==2.2.0\n\n# scipy\n"; err != nil || string(data) != want {
		t.Errorf("file = %q, %v; want %q", data, err, want)
	}
}

func TestRemovePinUsesLiteralPackageName(t *testing.T) {
	path := t.TempDir() + "/conda-meta/pinned"
	if err := AddPin(path, "r-base ==4.4.0"); err != nil {
		t.Fatal(err)
	}
	if err := RemovePin(path, "r.base"); err == nil {
		t.Fatal("regex-like package name unexpectedly removed a different pin")
	}
}

func TestPinOfABareNameTakesTheInstalledVersion(t *testing.T) {
	env, _ := fakeEnvironment(t)
	meta := filepath.Join(env.Root, "conda-meta")
	if err := os.MkdirAll(meta, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"history", "r-base-4.4.3-h06db8f6_16.json", "r-base64enc-0.1_3-r44h1.json"} {
		if err := os.WriteFile(filepath.Join(meta, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	if got, err := env.Pin("r-base"); err != nil || got != "r-base ==4.4.3" {
		t.Errorf("Pin(r-base) = %q, %v; want r-base ==4.4.3", got, err)
	}
	if got, err := env.Pin("r-base=4.4"); err != nil || got != "r-base=4.4" {
		t.Errorf("Pin(r-base=4.4) = %q, %v; want it unchanged", got, err)
	}
	if _, err := env.Pin("python"); err == nil {
		t.Error("Pin(python) = nil error for a package that is not installed")
	}
}
