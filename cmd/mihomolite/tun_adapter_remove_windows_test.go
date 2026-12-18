package main

import "testing"

func TestValidTunGUID(t *testing.T) {
	for _, tc := range []struct {
		guid string
		want bool
	}{
		{"{E3A30398-381A-426F-AFF7-88A40A4099E1}", true},
		{"{e3a30398-381a-426f-aff7-88a40a4099e1}", true},
		{"E3A30398-381A-426F-AFF7-88A40A4099E1", false},
		{"{E3A30398-381A-426F-AFF7-88A40A4099E}", false},
		{"{E3A30398-381A-426F-AFF7-88A40A4099EG}", false},
		{"", false},
		{"{E3A30398-381A-426F-AFF7-88A40A4099E1}\x00", false},
	} {
		if got := validTunGUID(tc.guid); got != tc.want {
			t.Fatalf("validTunGUID(%q) = %v, want %v", tc.guid, got, tc.want)
		}
	}
}

func TestMatchesOwnedWintunDeviceStrictGuard(t *testing.T) {
	const guid = "{E3A30398-381A-426F-AFF7-88A40A4099E1}"
	const otherGUID = "{B25AAF54-C072-4A5F-9EC0-957FB2A6D3A5}"

	for _, tc := range []struct {
		name             string
		expectedGUID     string
		instanceID       string
		hardwareIDs      []string
		service          string
		netCfgInstanceID string
		want             bool
	}{
		{
			name:             "exact match",
			expectedGUID:     guid,
			instanceID:       `SWD\WINTUN\` + guid,
			hardwareIDs:      []string{"Wintun"},
			service:          "wintun",
			netCfgInstanceID: guid,
			want:             true,
		},
		{
			name:             "case insensitive match",
			expectedGUID:     guid,
			instanceID:       `swd\wintun\{e3a30398-381a-426f-aff7-88a40a4099e1}`,
			hardwareIDs:      []string{"OTHER", "wintun"},
			service:          "WINTUN",
			netCfgInstanceID: "{e3a30398-381a-426f-aff7-88a40a4099e1}",
			want:             true,
		},
		{
			name:             "different wintun adapter rejected",
			expectedGUID:     guid,
			instanceID:       `SWD\WINTUN\` + otherGUID,
			hardwareIDs:      []string{"Wintun"},
			service:          "wintun",
			netCfgInstanceID: otherGUID,
			want:             false,
		},
		{
			name:             "physical NIC rejected",
			expectedGUID:     guid,
			instanceID:       `PCI\VEN_8086&DEV_15B8\` + guid,
			hardwareIDs:      []string{"PCI\\VEN_8086"},
			service:          "e1dexpress",
			netCfgInstanceID: guid,
			want:             false,
		},
		{
			name:             "non-wintun SWD adapter rejected",
			expectedGUID:     guid,
			instanceID:       `SWD\MSRRAS\` + guid,
			hardwareIDs:      []string{"Wintun"},
			service:          "wintun",
			netCfgInstanceID: guid,
			want:             false,
		},
		{
			name:             "wrong hardware id rejected",
			expectedGUID:     guid,
			instanceID:       `SWD\WINTUN\` + guid,
			hardwareIDs:      []string{"WintunExtra"},
			service:          "wintun",
			netCfgInstanceID: guid,
			want:             false,
		},
		{
			name:             "wrong service rejected",
			expectedGUID:     guid,
			instanceID:       `SWD\WINTUN\` + guid,
			hardwareIDs:      []string{"Wintun"},
			service:          "tap0901",
			netCfgInstanceID: guid,
			want:             false,
		},
		{
			name:             "mismatched NetCfgInstanceId rejected",
			expectedGUID:     guid,
			instanceID:       `SWD\WINTUN\` + guid,
			hardwareIDs:      []string{"Wintun"},
			service:          "wintun",
			netCfgInstanceID: otherGUID,
			want:             false,
		},
		{
			name:             "invalid expected GUID rejected",
			expectedGUID:     "not-a-guid",
			instanceID:       `SWD\WINTUN\not-a-guid`,
			hardwareIDs:      []string{"Wintun"},
			service:          "wintun",
			netCfgInstanceID: "not-a-guid",
			want:             false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := matchesOwnedWintunDevice(tc.expectedGUID, tc.instanceID, tc.hardwareIDs, tc.service, tc.netCfgInstanceID); got != tc.want {
				t.Fatalf("matchesOwnedWintunDevice = %v, want %v", got, tc.want)
			}
		})
	}
}
