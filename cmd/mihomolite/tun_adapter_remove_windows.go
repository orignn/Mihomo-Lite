package main

import (
	"errors"
	"regexp"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

var (
	tunGUIDPattern  = regexp.MustCompile(`\A\{[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12}\}\z`)
	guidDevClassNet = windows.GUID{Data1: 0x4d36e972, Data2: 0xe325, Data3: 0x11ce, Data4: [8]byte{0xbf, 0xc1, 0x08, 0x00, 0x2b, 0xe1, 0x03, 0x18}}
)

func validTunGUID(guid string) bool {
	return tunGUIDPattern.MatchString(guid)
}

func matchesOwnedWintunDevice(expectedGUID, instanceID string, hardwareIDs []string, service, netCfgInstanceID string) bool {
	if !validTunGUID(expectedGUID) {
		return false
	}
	if !strings.EqualFold(strings.TrimSpace(instanceID), `SWD\WINTUN\`+expectedGUID) {
		return false
	}
	if !strings.EqualFold(strings.TrimSpace(service), "wintun") {
		return false
	}
	if !strings.EqualFold(strings.TrimSpace(netCfgInstanceID), expectedGUID) {
		return false
	}
	for _, hwid := range hardwareIDs {
		if strings.EqualFold(strings.TrimSpace(hwid), "Wintun") {
			return true
		}
	}
	return false
}

func extractRegistryStringList(value any) []string {
	switch v := value.(type) {
	case []string:
		return v
	case string:
		if v == "" {
			return nil
		}
		return []string{v}
	default:
		return nil
	}
}

func readDeviceNetCfgInstanceID(devInfo windows.DevInfo, devData *windows.DevInfoData) (string, error) {
	keyHandle, err := devInfo.OpenDevRegKey(devData, windows.DICS_FLAG_GLOBAL, 0, windows.DIREG_DRV, windows.KEY_QUERY_VALUE)
	if err != nil {
		return "", err
	}
	key := registry.Key(keyHandle)
	defer key.Close()
	value, _, err := key.GetStringValue("NetCfgInstanceId")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(value), nil
}

// isWintunDevicePresent reports whether a live (DIGCF_PRESENT) SWD\WINTUN\{guid}
// PnP device currently exists. Used to distinguish real unbound Wintun adapters
// from NDIS tombstones or LWF filter sub-interfaces in GAA_FLAG_INCLUDE_ALL_INTERFACES.
func isWintunDevicePresent(guid string) (bool, error) {
	if !validTunGUID(guid) {
		return false, errors.New("无效的 TUN 接口 GUID")
	}
	devInfo, err := windows.SetupDiGetClassDevsEx(&guidDevClassNet, "SWD", 0, windows.DIGCF_PRESENT, 0, "")
	if err != nil {
		return false, err
	}
	defer devInfo.Close()
	want := `SWD\WINTUN\` + guid
	for index := 0; ; index++ {
		devData, err := devInfo.EnumDeviceInfo(index)
		if errors.Is(err, windows.ERROR_NO_MORE_ITEMS) {
			return false, nil
		}
		if err != nil {
			continue
		}
		instanceID, err := devInfo.DeviceInstanceID(devData)
		if err == nil && strings.EqualFold(strings.TrimSpace(instanceID), want) {
			return true, nil
		}
	}
}

// removeOwnedTunAdapter runs only inside the elevated TUN helper after the
// owned mihomo.exe core has already exited. It requires exact agreement across
// the session adapter name, saved LUID, LUID->GUID, SWD\WINTUN\{GUID} PnP
// instance ID, HardwareID ("Wintun"), Service ("wintun"), and driver registry
// NetCfgInstanceId before requesting a quiet DIF_REMOVE. It never bypasses
// independent post-removal verification.
func removeOwnedTunAdapter(id tunSessionIdentity) (bool, error) {
	if !id.valid() {
		return false, nil
	}
	guid, err := findTunAdapterExactGUID(id)
	if err != nil || guid == "" {
		return false, err
	}
	devInfo, err := windows.SetupDiGetClassDevsEx(&guidDevClassNet, "SWD", 0, 0, 0, "")
	if err != nil {
		return false, err
	}
	defer devInfo.Close()

	for index := 0; ; index++ {
		devData, err := devInfo.EnumDeviceInfo(index)
		if errors.Is(err, windows.ERROR_NO_MORE_ITEMS) {
			return false, nil
		}
		if err != nil {
			continue
		}
		instanceID, err := devInfo.DeviceInstanceID(devData)
		if err != nil || !strings.EqualFold(strings.TrimSpace(instanceID), `SWD\WINTUN\`+guid) {
			continue
		}
		rawHWID, err := devInfo.DeviceRegistryProperty(devData, windows.SPDRP_HARDWAREID)
		if err != nil {
			continue
		}
		rawService, err := devInfo.DeviceRegistryProperty(devData, windows.SPDRP_SERVICE)
		if err != nil {
			continue
		}
		service, _ := rawService.(string)
		netCfgID, err := readDeviceNetCfgInstanceID(devInfo, devData)
		if err != nil {
			continue
		}
		if !matchesOwnedWintunDevice(guid, instanceID, extractRegistryStringList(rawHWID), service, netCfgID) {
			continue
		}
		if installParams, err := devInfo.DeviceInstallParams(devData); err == nil {
			installParams.Flags |= windows.DI_QUIETINSTALL
			_ = devInfo.SetDeviceInstallParams(devData, installParams)
		}
		params := windows.RemoveDeviceParams{
			ClassInstallHeader: *windows.MakeClassInstallHeader(windows.DIF_REMOVE),
			Scope:              windows.DI_REMOVEDEVICE_GLOBAL,
		}
		if err := devInfo.SetClassInstallParams(devData, &params.ClassInstallHeader, uint32(unsafe.Sizeof(params))); err != nil {
			return false, err
		}
		if err := devInfo.CallClassInstaller(windows.DIF_REMOVE, devData); err != nil {
			return false, err
		}
		return true, nil
	}
}
