package legacy

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDevelopmentStageDescriptionStartupProtectsNativeSecondElementRead(t *testing.T) {
	for _, test := range []struct {
		description string
		valid       bool
	}{
		{"", false}, {"DEV reconstruction", false}, {"DEV race,", false},
		{",DEV finish", false}, {"DEV race, ,DEV finish", false},
		{"DEV local race,DEV reach the finish", true},
		{"DEV local race,DEV reach the finish,DEV optional detail", true},
	} {
		t.Run(test.description, func(t *testing.T) {
			markup := `<root><row category="100" chapter="1" section="1" description="` + test.description + `"/></root>`
			directory := writeChapterFixture(t, "development-only", markup)
			manifestPath := filepath.Join(directory, "manifest.json")
			data, err := os.ReadFile(manifestPath)
			if err != nil {
				t.Fatal(err)
			}
			var manifest map[string]any
			if err := json.Unmarshal(data, &manifest); err != nil {
				t.Fatal(err)
			}
			record := manifest["tables"].([]any)[0].(map[string]any)
			record["id"], record["name"] = 28, "stage_story"
			data, err = json.Marshal(manifest)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(manifestPath, data, 0o600); err != nil {
				t.Fatal(err)
			}
			_, err = loadTables(directory)
			if test.valid && err != nil {
				t.Fatalf("valid native description array rejected: %v", err)
			}
			if !test.valid && (err == nil || !strings.Contains(err.Error(), "description")) {
				t.Fatalf("unsafe native description array accepted: %v", err)
			}
		})
	}
}
