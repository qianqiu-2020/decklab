package stationuart

import (
	"errors"
	"regexp"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const nativeWindowsEnumeration = true

var (
	setupPortName = regexp.MustCompile(`(?i)^COM[0-9]+$`)
	configManager = windows.NewLazySystemDLL("CfgMgr32.dll")
	getParent     = configManager.NewProc("CM_Get_Parent")
	getDeviceID   = configManager.NewProc("CM_Get_Device_IDW")
)

func windowsEnumerate() ([]Port, error) {
	rows, err := windowsPorts("")
	if err != nil {
		return nil, err
	}
	return windowsSnapshot(rows)
}

// PortIdentity verifies the live COM mapping without opening the port. Use
// the PnP instance itself here, preserving the legacy terminal hash below.
func PortIdentity(device string) ([3]uint64, bool) {
	return windowsDriverIdentity(device, windowsPorts)
}

func ControllerCandidate(device string) (string, bool) {
	rows, err := windowsPorts("")
	if err != nil {
		return "", false
	}
	found := false
	var id string
	for _, row := range rows {
		if !strings.EqualFold(device, row.Device) {
			continue
		}
		if found || row.Vendor != decimalUSBID("303a") || row.Product != decimalUSBID("1001") {
			return "", false
		}
		found = true
		id = strings.TrimSpace(row.Serial)
	}
	return id, found
}

func windowsPorts(driverPort string) ([]WindowsPort, error) {
	var rows []WindowsPort
	seen := make(map[windows.GUID]bool)
	// Setup classes also include CDC ports that do not publish the COM interface
	// GUID, plus modems that expose their port through the device registry key.
	for _, name := range []string{"Ports", "Modem"} {
		classes, err := windows.SetupDiClassGuidsFromNameEx(name, "")
		if err != nil {
			return nil, err
		}
		for _, class := range classes {
			if seen[class] {
				continue
			}
			seen[class] = true
			ports, err := windowsClassPorts(class, driverPort)
			if err != nil {
				return nil, err
			}
			rows = append(rows, ports...)
		}
	}
	return rows, nil
}

func windowsClassPorts(class windows.GUID, driverPort string) ([]WindowsPort, error) {
	list, err := windows.SetupDiGetClassDevsEx(&class, "", 0, windows.DIGCF_PRESENT, 0, "")
	if err != nil {
		return nil, err
	}
	defer list.Close()
	var rows []WindowsPort
	// The former collector retained the last composite suffix within a setup
	// class. Changing that affects persisted attachment hashes on mixed hubs.
	var interfaceSuffix string
	for index := 0; ; index++ {
		device, err := list.EnumDeviceInfo(index)
		if errors.Is(err, windows.ERROR_NO_MORE_ITEMS) {
			return rows, nil
		}
		if err != nil {
			return nil, err
		}
		name, err := windowsPortName(list, device)
		if err != nil {
			return nil, err
		}
		if !setupPortName.MatchString(name) || driverPort != "" && !strings.EqualFold(name, driverPort) {
			continue
		}
		id, err := list.DeviceInstanceID(device)
		if err != nil {
			if driverPort != "" {
				return nil, err // A generic hardware ID is insufficient for a driver command.
			}
			fallback, fallbackErr := firstWindowsProperty(list, device, windows.SPDRP_HARDWAREID)
			if fallbackErr != nil || fallback == nil || *fallback == "" {
				return nil, err
			}
			id = *fallback
		}
		var location *string
		if driverPort != "" || strings.HasPrefix(id, "USB") {
			location, err = firstWindowsProperty(list, device, windows.SPDRP_LOCATION_PATHS)
			if err != nil {
				return nil, err
			}
		}
		if driverPort != "" {
			row := WindowsPort{Device: name, HardwareID: id}
			if location != nil {
				row.Location = *location
			}
			rows = append(rows, row)
			continue
		}
		ancestor := device.DevInst
		row, err := windowsPortIdentity(name, id, location, &interfaceSuffix, func() (string, error) {
			return windowsParentID(&ancestor)
		})
		if err != nil {
			return nil, err
		}
		rows = append(rows, row)
	}
}

func windowsPortName(list windows.DevInfo, device *windows.DevInfoData) (string, error) {
	handle, err := list.OpenDevRegKey(device, windows.DICS_FLAG_GLOBAL, 0, windows.DIREG_DEV, registry.QUERY_VALUE)
	if errors.Is(err, windows.ERROR_KEY_DOES_NOT_EXIST) || errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	key := registry.Key(handle)
	defer key.Close()
	value, _, err := key.GetStringValue("PortName")
	if errors.Is(err, registry.ErrNotExist) {
		return "", nil
	}
	return value, err
}

func firstWindowsProperty(list windows.DevInfo, device *windows.DevInfoData, property windows.SPDRP) (*string, error) {
	value, err := list.DeviceRegistryProperty(device, property)
	if errors.Is(err, windows.ERROR_INVALID_DATA) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	switch data := value.(type) {
	case string:
		return &data, nil
	case []string:
		if len(data) > 0 {
			return &data[0], nil
		}
	}
	return nil, nil
}

func windowsParentID(device *windows.DEVINST) (string, error) {
	var parent windows.DEVINST
	code, _, _ := getParent.Call(uintptr(unsafe.Pointer(&parent)), uintptr(*device), 0)
	switch result := windows.CONFIGRET(code); result {
	case windows.CR_NO_SUCH_DEVNODE:
		return "", nil
	case windows.CR_SUCCESS:
		*device = parent
	default:
		return "", result
	}
	var instance [windows.MAX_DEVICE_ID_LEN]uint16
	code, _, _ = getDeviceID.Call(uintptr(parent), uintptr(unsafe.Pointer(&instance[0])), uintptr(len(instance)), 0)
	if result := windows.CONFIGRET(code); result != windows.CR_SUCCESS {
		return "", result
	}
	return windows.UTF16ToString(instance[:]), nil
}
