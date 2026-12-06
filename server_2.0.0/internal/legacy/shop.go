package legacy

import (
	"encoding/xml"
	"strings"
)

// EmptyNormalShopProvider proves a configured development shop contains no
// displayed products and no active payment catalog. It does not implement
// purchasing, payment verification, or arbitrary empty-shop fallbacks.
type EmptyNormalShopProvider interface {
	EmptyNormalShop() bool
}

func (p *directoryTables) EmptyNormalShop() bool { return p.emptyNormalShop }

type configuredRow struct {
	XMLName    xml.Name
	Attributes []xml.Attr `xml:",any,attr"`
	Inner      string     `xml:",innerxml"`
}

func configuredRows(data []byte) ([]configuredRow, bool) {
	var document struct {
		XMLName xml.Name
		Rows    []configuredRow `xml:",any"`
	}
	if err := xml.Unmarshal(data, &document); err != nil || document.XMLName.Local != "root" || len(document.Rows) == 0 {
		return nil, false
	}
	for _, row := range document.Rows {
		if row.XMLName.Local != "row" || strings.TrimSpace(row.Inner) != "" {
			return nil, false
		}
	}
	return document.Rows, true
}

func hiddenNormalShop(data []byte) bool {
	rows, ok := configuredRows(data)
	if !ok {
		return false
	}
	for _, row := range rows {
		hidden, seen := false, false
		for _, attribute := range row.Attributes {
			if attribute.Name.Local == "store_display" {
				if seen {
					return false
				}
				seen, hidden = true, strings.TrimSpace(attribute.Value) == "0"
			}
		}
		if !seen || !hidden {
			return false
		}
	}
	return true
}

// Native-required dummy table rows may have id=1. That bookkeeping key alone
// does not enable a product: every business field must explicitly be empty/0.
// Any nonempty channel code, product identifier/name, price/count, or VIP reward
// prevents an empty-shop success. Unknown nonzero attributes also fail closed.
func disabledPaymentCatalog(data []byte) bool {
	rows, ok := configuredRows(data)
	if !ok {
		return false
	}
	for _, row := range rows {
		for _, attribute := range row.Attributes {
			if attribute.Name.Space != "" {
				return false
			}
			if attribute.Name.Local == "id" {
				continue
			}
			value := strings.TrimSpace(attribute.Value)
			if value != "" && value != "0" {
				return false
			}
		}
	}
	return true
}
