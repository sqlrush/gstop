package monitor

import (
	"math"

	"gstop/internal/dbconn"
)

func validMemoryValue(value any) bool {
	n, ok := sFloat(value)
	return ok && n >= 0 && !math.IsNaN(n) && !math.IsInf(n, 0)
}

func validMemoryColumns(rows []dbconn.Row, columns ...int) bool {
	for _, row := range rows {
		for _, column := range columns {
			if !validMemoryValue(row.Col(column)) {
				return false
			}
		}
	}
	return true
}

// rowsHaveWidth rejects result sets associated with a different concurrent
// query before their positional fields reach a monitor snapshot.
func rowsHaveWidth(rows []dbconn.Row, width int) bool {
	for _, row := range rows {
		if len(row) != width {
			return false
		}
	}
	return true
}
