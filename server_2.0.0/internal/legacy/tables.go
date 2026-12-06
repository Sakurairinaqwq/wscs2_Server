package legacy

import (
	"archive/zip"
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"
)

const maxTableBytes = 16 << 20

// Table contains bytes in the exact response representation: a ZIP for normal
// tables, and plain XML in ActivityInfo for the two activity table types.
type Table struct {
	Name         string
	MD5          string
	Data         []byte
	ActivityInfo string
}

// TableProvider is read-only during serving. Implementations must not mutate
// returned byte slices, and should perform I/O and validation before startup.
type TableProvider interface {
	Lookup(name string) (Table, bool)
}

type TableInfo struct {
	ID   uint32
	Name string
	MD5  string
	Size uint64
}

// TableCatalog describes the authoritative static update set (IDs 0..56 except
// robot table 53). Activities (57/58) and robot data use independent requests.
// The native
// getData consumer feeds each file_name directly into GetStaticTableIndex and
// queues getTable, so names are plain protocol table names, not file paths.
type TableCatalog interface {
	ListTables() []TableInfo
}

// EmptyCarCollectionProvider can explicitly describe a configured empty
// development collection, without claiming collection rewards are implemented.
type EmptyCarCollectionProvider interface {
	EmptyCarCollection() bool
}

// LoadTables validates and caches a complete table directory without opening a
// database or listener. The same immutable provider can be passed to New after
// startup checks. An empty directory disables table overrides.
func LoadTables(directory string) (TableProvider, error) {
	if directory == "" {
		return nil, nil
	}
	return loadTables(directory)
}

// WithTables loads a manifest and validates every file before accepting traffic.
// An empty path intentionally disables table overrides. No directories are made.
func WithTables(directory string) Option {
	return func(options *options) error {
		if directory == "" {
			return nil
		}
		provider, err := LoadTables(directory)
		if err != nil {
			return err
		}
		options.tables = provider
		return nil
	}
}

type directoryTables struct {
	tables              map[string]Table
	catalog             []TableInfo
	emptyCarCollection  bool
	emptyNormalShop     bool
	emptyChapterRewards bool
	backgroundBenefits  map[string]BackgroundBenefitDefinition
	disabledFastStage   string
}

func (p *directoryTables) Lookup(name string) (Table, bool) {
	t, ok := p.tables[name]
	return t, ok
}

func (p *directoryTables) ListTables() []TableInfo {
	return append([]TableInfo(nil), p.catalog...)
}

func (p *directoryTables) EmptyCarCollection() bool { return p.emptyCarCollection }

type tableManifest struct {
	Profile string `json:"profile"`
	Tables  []struct {
		ID       uint32 `json:"id"`
		Name     string `json:"name"`
		File     string `json:"file"`
		Source   string `json:"source"`
		MD5      string `json:"md5"`
		Size     uint64 `json:"size"`
		Activity bool   `json:"activity"`
	} `json:"tables"`
}

func loadTables(directory string) (*directoryTables, error) {
	root, err := filepath.Abs(directory)
	if err != nil {
		return nil, err
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return nil, fmt.Errorf("legacy tables directory: %w", err)
	}
	manifestPath, err := tableFilePath(root, "manifest.json")
	if err != nil {
		return nil, err
	}
	manifestData, err := readBoundedFile(manifestPath, maxTableBytes)
	if err != nil {
		return nil, fmt.Errorf("legacy table manifest: %w", err)
	}
	var manifest tableManifest
	if err := json.Unmarshal(manifestData, &manifest); err != nil {
		return nil, fmt.Errorf("legacy table manifest: %w", err)
	}
	if len(manifest.Tables) == 0 || len(manifest.Tables) > 256 {
		return nil, errors.New("legacy: table manifest must contain 1..256 tables")
	}
	provider := &directoryTables{tables: make(map[string]Table)}
	ids := make(map[uint32]bool)
	totalBytes := 0
	shopPresent, shopHidden, iapPresent, iapDisabled := false, false, false, false
	vipDisabled := true
	benefitSources := make(map[string][]byte)
	for _, record := range manifest.Tables {
		if record.Name == "" || strings.ContainsAny(record.Name, "/\\\x00") || strings.Contains(record.Name, "..") || record.ID > 58 || ids[record.ID] {
			return nil, fmt.Errorf("legacy: invalid or duplicate table %q/%d", record.Name, record.ID)
		}
		if _, exists := provider.tables[record.Name]; exists {
			return nil, fmt.Errorf("legacy: duplicate table name %q", record.Name)
		}
		ids[record.ID] = true
		file, err := tableFilePath(root, record.File)
		if err != nil {
			return nil, err
		}
		payload, err := readBoundedFile(file, maxTableBytes)
		if err != nil {
			return nil, fmt.Errorf("legacy table %s: %w", record.Name, err)
		}
		if record.Size != 0 && record.Size != uint64(len(payload)) {
			return nil, fmt.Errorf("legacy table %s: payload size mismatch", record.Name)
		}
		totalBytes += len(payload)
		if totalBytes > 64<<20 {
			return nil, errors.New("legacy: combined table payload exceeds 64 MiB")
		}
		var xmlData []byte
		if record.Activity {
			if record.ID < 57 {
				return nil, fmt.Errorf("legacy table %s: invalid activity ID", record.Name)
			}
			xmlData = payload
		} else {
			if record.ID >= 57 {
				return nil, fmt.Errorf("legacy table %s: activity XML required", record.Name)
			}
			xmlData, err = firstZipXML(payload)
			if err != nil {
				return nil, fmt.Errorf("legacy table %s: %w", record.Name, err)
			}
		}
		if err := validateMarkup(xmlData); err != nil {
			return nil, fmt.Errorf("legacy table %s: %w", record.Name, err)
		}
		digest := md5.Sum(xmlData)
		md5Text := hex.EncodeToString(digest[:])
		if record.MD5 != md5Text {
			return nil, fmt.Errorf("legacy table %s: XML MD5 mismatch", record.Name)
		}
		table := Table{Name: record.Name, MD5: md5Text}
		if record.Activity {
			table.ActivityInfo = string(xmlData)
		} else {
			table.Data = payload
		}
		provider.tables[record.Name] = table
		if record.ID < 57 && record.ID != 53 {
			provider.catalog = append(provider.catalog, TableInfo{ID: record.ID, Name: record.Name, MD5: md5Text, Size: uint64(len(payload))})
		}
		if manifest.Profile == "development-only" && record.Name == "car_collect" {
			provider.emptyCarCollection = isEmptyDevelopmentCollection(xmlData)
		}
		if manifest.Profile == "development-only" {
			if expected, ok := backgroundBenefitTableIDs[record.Name]; ok && record.ID == expected {
				benefitSources[record.Name] = xmlData
			}
			switch record.Name {
			case "activity_global":
				if err := validateDevelopmentActivityGlobalTiming(xmlData); err != nil {
					return nil, fmt.Errorf("legacy table %s: %w", record.Name, err)
				}
			case "stage_story":
				if err := validateDevelopmentStageDescriptions(xmlData); err != nil {
					return nil, fmt.Errorf("legacy table %s: %w", record.Name, err)
				}
			case "shop_android":
				shopPresent, shopHidden = true, hiddenNormalShop(xmlData)
			case "iap_android":
				iapPresent, iapDisabled = true, disabledPaymentCatalog(xmlData)
			case "iap_vipcard":
				vipDisabled = disabledPaymentCatalog(xmlData)
			case "stage_chapter_reward":
				provider.emptyChapterRewards = noConfiguredChapterRewards(xmlData)
			}
		}
		if record.Source != "" {
			sourcePath, err := tableFilePath(root, record.Source)
			if err != nil {
				return nil, err
			}
			source, err := readBoundedFile(sourcePath, maxTableBytes)
			if err != nil || !bytes.Equal(source, xmlData) {
				return nil, fmt.Errorf("legacy table %s: source XML mismatch or unreadable", record.Name)
			}
		}
	}
	if manifest.Profile == "development-only" {
		provider.backgroundBenefits = configuredBackgroundBenefits(benefitSources)
		provider.disabledFastStage = configuredDisabledFastStage(benefitSources["global"], benefitSources["player_vip"])
	}
	provider.emptyNormalShop = manifest.Profile == "development-only" && shopPresent && shopHidden && iapPresent && iapDisabled && vipDisabled
	sort.Slice(provider.catalog, func(i, j int) bool { return provider.catalog[i].ID < provider.catalog[j].ID })
	return provider, nil
}

func isEmptyDevelopmentCollection(data []byte) bool {
	var document struct {
		XMLName xml.Name
		Rows    []struct {
			XMLName xml.Name
			Attrs   []xml.Attr `xml:",any,attr"`
			Inner   string     `xml:",innerxml"`
		} `xml:",any"`
	}
	if err := xml.Unmarshal(data, &document); err != nil || document.XMLName.Local != "root" || len(document.Rows) != 1 {
		return false
	}
	row := document.Rows[0]
	return row.XMLName.Local == "row" && len(row.Attrs) == 0 && strings.TrimSpace(row.Inner) == ""
}

func tableFilePath(root, name string) (string, error) {
	if name == "" || filepath.IsAbs(name) || filepath.VolumeName(name) != "" || strings.ContainsAny(name, ":\x00") || strings.Contains(name, "..") || strings.HasPrefix(name, "/") || strings.HasPrefix(name, "\\") {
		return "", fmt.Errorf("legacy: unsafe table file %q", name)
	}
	full, err := filepath.EvalSymlinks(filepath.Join(root, filepath.FromSlash(name)))
	if err != nil {
		return "", err
	}
	relative, err := filepath.Rel(root, full)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) || filepath.IsAbs(relative) {
		return "", fmt.Errorf("legacy: table file escapes configured directory: %q", name)
	}
	return full, nil
}

func readBoundedFile(path string, limit int64) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return nil, errors.New("not a bounded regular file")
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, errors.New("table file exceeds limit or is unreadable")
	}
	return data, nil
}

func firstZipXML(payload []byte) ([]byte, error) {
	reader, err := zip.NewReader(bytes.NewReader(payload), int64(len(payload)))
	if err != nil || len(reader.File) == 0 {
		return nil, errors.New("normal table is not a non-empty ZIP")
	}
	entry := reader.File[0]
	if entry.FileInfo().IsDir() || entry.UncompressedSize64 > maxTableBytes || entry.Flags&1 != 0 {
		return nil, errors.New("invalid or oversized first table ZIP entry")
	}
	file, err := entry.Open()
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxTableBytes+1))
	if err != nil || len(data) > maxTableBytes {
		return nil, errors.New("table ZIP XML exceeds limit or is unreadable")
	}
	return data, nil
}

func validateMarkup(data []byte) error {
	if !utf8.Valid(data) {
		return errors.New("table XML is not UTF-8")
	}
	markup := bytes.TrimSpace(bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf}))
	// The native ParseMarkupLangFile also accepts a UTF-8 JSON object when
	// its first significant character is '{'. Original table syntax is not
	// assumed to be XML merely because development fixtures use XML.
	if len(markup) > 0 && markup[0] == '{' {
		if !json.Valid(markup) {
			return errors.New("table markup contains invalid JSON")
		}
		return nil
	}
	decoder := xml.NewDecoder(bytes.NewReader(markup))
	depth, roots := 0, 0
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("invalid XML: %w", err)
		}
		switch token := token.(type) {
		case xml.StartElement:
			if depth == 0 {
				roots++
			}
			depth++
			if depth > 64 {
				return errors.New("table XML nesting exceeds limit")
			}
		case xml.EndElement:
			depth--
		case xml.CharData:
			if depth == 0 && len(bytes.TrimSpace(token)) != 0 {
				return errors.New("non-whitespace text outside table root")
			}
		}
	}
	if roots != 1 || depth != 0 {
		return errors.New("table XML must have exactly one root")
	}
	return nil
}
