package model

import (
	"encoding/json"
	"testing"
)

func TestTimingDataLapHistoryUsesMergedUpdate(t *testing.T) {
	for _, test := range []struct {
		name       string
		initial    *DriverTimingData
		update     string
		wantPitted bool
	}{
		{
			name:   "new driver",
			update: `{"Lines":{"44":{"Position":"2","Sectors":{"0":{"Value":"10.000"},"1":{"Value":"20.000"},"2":{"Value":"30.000"}}}}}`,
		},
		{
			name: "third sector extends slice",
			initial: &DriverTimingData{
				Position: "1",
				Sectors:  []SectorTiming{{Value: "10.000"}, {Value: "20.000"}},
			},
			update: `{"Lines":{"44":{"Position":"2","Sectors":{"2":{"Value":"30.000"}}}}}`,
		},
		{
			name: "pit entry and position updated together",
			initial: &DriverTimingData{
				Position: "1",
				Sectors:  []SectorTiming{{Value: "10.000"}, {Value: "20.000"}, {Value: "25.000"}},
			},
			update:     `{"Lines":{"44":{"Position":"2","InPit":true,"Sectors":{"2":{"Value":"30.000"}}}}}`,
			wantPitted: true,
		},
		{
			name: "pit exit updated together",
			initial: &DriverTimingData{
				Position: "1",
				Sectors:  []SectorTiming{{Value: "10.000"}, {Value: "20.000"}, {Value: "25.000"}},
			},
			update:     `{"Lines":{"44":{"Position":"2","PitOut":true,"Sectors":{"2":{"Value":"30.000"}}}}}`,
			wantPitted: true,
		},
		{
			name: "deleted fields applied before lap capture",
			initial: &DriverTimingData{
				Position: "1",
				InPit:    true,
				Sectors:  []SectorTiming{{Value: "10.000"}, {Value: "20.000"}, {Value: "25.000"}},
			},
			update: `{"Lines":{"44":{"Position":"2","_deleted":["InPit"],"Sectors":{"2":{"Value":"30.000"}}}}}`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			state := NewEmptyGlobalState()
			if test.initial != nil {
				state.R.TimingData.Lines["44"] = *test.initial
			}
			if err := state.ApplyFeedUpdate([]interface{}{"TimingData", json.RawMessage(test.update)}); err != nil {
				t.Fatal(err)
			}

			laps := state.R.LapHistoryMap["44"].CompletedLaps
			if len(laps) != 1 {
				t.Fatalf("got %d completed laps, want 1", len(laps))
			}
			lap := laps[0]
			if lap.LapTime != "1:00.000" {
				t.Errorf("lap time = %q, want 1:00.000", lap.LapTime)
			}
			if len(lap.Sectors) != 3 {
				t.Fatalf("got %d sectors, want 3", len(lap.Sectors))
			}
			if lap.Sectors[2].Value != "30.000" {
				t.Errorf("third sector = %q, want 30.000", lap.Sectors[2].Value)
			}
			if lap.Position != "2" {
				t.Errorf("position = %q, want 2", lap.Position)
			}
			if lap.Pitted != test.wantPitted {
				t.Errorf("pitted = %v, want %v", lap.Pitted, test.wantPitted)
			}
		})
	}
}

func TestTimingDataDoesNotSaveLapWithoutFinalSectorTime(t *testing.T) {
	for _, update := range []string{
		`{"Position":"2"}`,
		`{"Sectors":{"0":{"Value":"10.000"}}}`,
		`{"Sectors":{"2":{"OverallFastest":true}}}`,
		`{"Sectors":{"2":{"Value":""}}}`,
	} {
		t.Run(update, func(t *testing.T) {
			state := NewEmptyGlobalState()
			state.R.TimingData.Lines["44"] = DriverTimingData{
				Sectors: []SectorTiming{{Value: "10.000"}, {Value: "20.000"}, {Value: "30.000"}},
			}
			payload := json.RawMessage(`{"Lines":{"44":` + update + `}}`)
			if err := state.ApplyFeedUpdate([]interface{}{"TimingData", payload}); err != nil {
				t.Fatal(err)
			}
			if len(state.R.LapHistoryMap["44"].CompletedLaps) != 0 {
				t.Fatal("saved a lap without a non-empty third-sector time update")
			}
		})
	}
}
