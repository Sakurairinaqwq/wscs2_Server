package legacy

import (
	"encoding/xml"
	"errors"
	"fmt"
	"strings"
)

// PopupViewStageStart reads description[0] and description[1] without checking
// the native array length. Refuse development data which can crash that client.
func validateDevelopmentStageDescriptions(data []byte) error {
	var document struct {
		XMLName xml.Name `xml:"root"`
		Rows    []struct {
			Category    uint32 `xml:"category,attr"`
			Chapter     uint32 `xml:"chapter,attr"`
			Section     uint32 `xml:"section,attr"`
			Description string `xml:"description,attr"`
		} `xml:"row"`
	}
	if err := xml.Unmarshal(data, &document); err != nil {
		return fmt.Errorf("development stage description XML: %w", err)
	}
	if len(document.Rows) == 0 {
		return errors.New("development stage table requires rows")
	}
	for _, row := range document.Rows {
		parts := strings.Split(row.Description, ",")
		if len(parts) < 2 {
			return fmt.Errorf("development stage %d-%d-%d description requires at least two comma-separated nonempty strings", row.Category, row.Chapter, row.Section)
		}
		for _, part := range parts {
			if strings.TrimSpace(part) == "" {
				return fmt.Errorf("development stage %d-%d-%d description contains an empty string", row.Category, row.Chapter, row.Section)
			}
		}
	}
	return nil
}
