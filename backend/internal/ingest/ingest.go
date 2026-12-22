package ingest

import (
	"encoding/csv"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"ecoledger/backend/internal/validate"
)

// ParseReadingsCSV reads readings.csv (ts,machine_code,resource,value,unit[,cumulative]).
func ParseReadingsCSV(r io.Reader) ([]validate.RawReading, error) {
	cr := csv.NewReader(r)
	cr.TrimLeadingSpace = true
	header, err := cr.Read()
	if err != nil {
		return nil, fmt.Errorf("read header: %w", err)
	}
	colIdx := map[string]int{}
	for i, h := range header {
		colIdx[strings.TrimSpace(strings.ToLower(h))] = i
	}
	for _, req := range []string{"ts", "machine_code", "resource", "value", "unit"} {
		if _, ok := colIdx[req]; !ok {
			return nil, fmt.Errorf("missing required column %q in readings.csv", req)
		}
	}

	var out []validate.RawReading
	lineNum := 1
	for {
		rec, err := cr.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", lineNum+1, err)
		}
		lineNum++
		tsStr := strings.TrimSpace(rec[colIdx["ts"]])
		ts, err := parseTimestamp(tsStr)
		if err != nil {
			return nil, fmt.Errorf("line %d invalid ts %q: %w", lineNum, tsStr, err)
		}
		valStr := strings.TrimSpace(rec[colIdx["value"]])
		val, err := strconv.ParseFloat(valStr, 64)
		if err != nil {
			return nil, fmt.Errorf("line %d invalid value %q: %w", lineNum, valStr, err)
		}
		isCum := false
		if idx, ok := colIdx["cumulative"]; ok && idx < len(rec) {
			isCum = strings.EqualFold(strings.TrimSpace(rec[idx]), "true")
		}
		out = append(out, validate.RawReading{
			TS:           ts.UTC(),
			MachineCode:  strings.TrimSpace(rec[colIdx["machine_code"]]),
			Resource:     strings.TrimSpace(rec[colIdx["resource"]]),
			Value:        val,
			Unit:         strings.TrimSpace(rec[colIdx["unit"]]),
			IsCumulative: isCum,
		})
	}
	return out, nil
}

// ParseBatchesCSV reads batches.csv (batch_code,product_code,machine_code,start,end,quantity,flexible,window_start,window_end[,weight]).
func ParseBatchesCSV(r io.Reader) ([]validate.RawBatchUsage, error) {
	cr := csv.NewReader(r)
	cr.TrimLeadingSpace = true
	header, err := cr.Read()
	if err != nil {
		return nil, fmt.Errorf("read header: %w", err)
	}
	colIdx := map[string]int{}
	for i, h := range header {
		colIdx[strings.TrimSpace(strings.ToLower(h))] = i
	}
	for _, req := range []string{"batch_code", "product_code", "machine_code", "start", "end", "quantity"} {
		if _, ok := colIdx[req]; !ok {
			return nil, fmt.Errorf("missing required column %q in batches.csv", req)
		}
	}

	var out []validate.RawBatchUsage
	lineNum := 1
	for {
		rec, err := cr.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", lineNum+1, err)
		}
		lineNum++

		start, err := parseTimestamp(strings.TrimSpace(rec[colIdx["start"]]))
		if err != nil {
			return nil, fmt.Errorf("line %d invalid start: %w", lineNum, err)
		}
		end, err := parseTimestamp(strings.TrimSpace(rec[colIdx["end"]]))
		if err != nil {
			return nil, fmt.Errorf("line %d invalid end: %w", lineNum, err)
		}
		qty, err := strconv.ParseFloat(strings.TrimSpace(rec[colIdx["quantity"]]), 64)
		if err != nil {
			return nil, fmt.Errorf("line %d invalid quantity: %w", lineNum, err)
		}

		flex := false
		if idx, ok := colIdx["flexible"]; ok && idx < len(rec) {
			flex = strings.EqualFold(strings.TrimSpace(rec[idx]), "true")
		}
		var wsPtr, wePtr *time.Time
		if idx, ok := colIdx["window_start"]; ok && idx < len(rec) && strings.TrimSpace(rec[idx]) != "" {
			t, err := parseTimestamp(strings.TrimSpace(rec[idx]))
			if err != nil {
				return nil, fmt.Errorf("line %d invalid window_start %q: %w", lineNum, strings.TrimSpace(rec[idx]), err)
			}
			tu := t.UTC()
			wsPtr = &tu
		}
		if idx, ok := colIdx["window_end"]; ok && idx < len(rec) && strings.TrimSpace(rec[idx]) != "" {
			t, err := parseTimestamp(strings.TrimSpace(rec[idx]))
			if err != nil {
				return nil, fmt.Errorf("line %d invalid window_end %q: %w", lineNum, strings.TrimSpace(rec[idx]), err)
			}
			tu := t.UTC()
			wePtr = &tu
		}
		weight := 1.0
		if idx, ok := colIdx["weight"]; ok && idx < len(rec) && strings.TrimSpace(rec[idx]) != "" {
			if w, err := strconv.ParseFloat(strings.TrimSpace(rec[idx]), 64); err == nil && w > 0 {
				weight = w
			}
		}

		out = append(out, validate.RawBatchUsage{
			BatchCode:   strings.TrimSpace(rec[colIdx["batch_code"]]),
			ProductCode: strings.TrimSpace(rec[colIdx["product_code"]]),
			MachineCode: strings.TrimSpace(rec[colIdx["machine_code"]]),
			Start:       start.UTC(),
			End:         end.UTC(),
			Quantity:    qty,
			Flexible:    flex,
			WindowStart: wsPtr,
			WindowEnd:   wePtr,
			Weight:      weight,
		})
	}
	return out, nil
}

func parseTimestamp(s string) (time.Time, error) {
	layouts := []string{
		time.RFC3339,
		"2006-01-02T15:04:05",
		"2006-01-02 15:04:05",
	}
	for _, l := range layouts {
		if t, err := time.Parse(l, s); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("unrecognized timestamp format %q", s)
}
