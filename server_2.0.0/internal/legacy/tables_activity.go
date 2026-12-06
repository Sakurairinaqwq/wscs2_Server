package legacy

import (
	"encoding/xml"
	"errors"
	"fmt"
	"strconv"
)

// The native table loader multiplies these XML seconds by1000 into uint32
// milliseconds. A zero value can expire a request on its first Tick, before even
// a successful local reply arrives. Zero cooldowns also remove polling throttles.
// Require explicit positive development values without conversion overflow.
func validateDevelopmentActivityGlobalTiming(data []byte) error {
	var document struct {
		XMLName xml.Name `xml:"root"`
		Rows    []struct {
			MessageTimeout           string `xml:"msg_timeout,attr"`
			BackgroundMessageTimeout string `xml:"bg_msg_timeout,attr"`
			ActivityTableCD          string `xml:"activity_table_cd,attr"`
			NormalTableCD            string `xml:"normal_table_cd,attr"`
			NoticeCD                 string `xml:"notice_cd,attr"`
		} `xml:"row"`
	}
	if err := xml.Unmarshal(data, &document); err != nil {
		return fmt.Errorf("development activity timing XML: %w", err)
	}
	if len(document.Rows) != 1 {
		return errors.New("development activity_global requires exactly one row")
	}
	row := document.Rows[0]
	for _, field := range []struct{ name, value string }{
		{"msg_timeout", row.MessageTimeout},
		{"bg_msg_timeout", row.BackgroundMessageTimeout},
		{"activity_table_cd", row.ActivityTableCD},
		{"normal_table_cd", row.NormalTableCD},
		{"notice_cd", row.NoticeCD},
	} {
		seconds, err := strconv.ParseUint(field.value, 10, 32)
		if err != nil || seconds == 0 || seconds > (1<<32-1)/1000 {
			return fmt.Errorf("development %s must be positive integer seconds without uint32 millisecond overflow", field.name)
		}
	}
	return nil
}
