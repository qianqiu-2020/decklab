package stationuart

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	usbHubNodeInfo     = 258
	usbHubChildName    = 261
	usbHubDriverKey    = 264
	usbHubConnection   = 274
	usbHubCompanion    = 278
	usbHubConnectionV2 = 279
)

var (
	usbWindowsSetupAPI  = windows.NewLazySystemDLL("setupapi.dll")
	usbEnumInterfaces   = usbWindowsSetupAPI.NewProc("SetupDiEnumDeviceInterfaces")
	usbInterfaceDetail  = usbWindowsSetupAPI.NewProc("SetupDiGetDeviceInterfaceDetailW")
	usbDevNodeProperty  = configManager.NewProc("CM_Get_DevNode_PropertyW")
	usbPortFriendlyName = regexp.MustCompile(`(?i)\((COM[0-9]+)\)$`)
	usbHubInterfaceGUID = windows.GUID{Data1: 0xf18a0e88, Data2: 0xc30c, Data3: 0x11d0,
		Data4: [8]byte{0x88, 0x15, 0x00, 0xa0, 0xc9, 0x06, 0xbe, 0xd8}}
	usbLastArrival = windows.DEVPROPKEY{FmtID: windows.DEVPROPGUID{Data1: 0x83da6326, Data2: 0x97a6,
		Data3: 0x4088, Data4: [8]byte{0x94, 0x53, 0xa1, 0x92, 0x3f, 0x57, 0x3b, 0x29}}, PID: 102}
)

type usbSetupInterface struct {
	size     uint32
	class    windows.GUID
	flags    uint32
	reserved uintptr
}

type usbSetupDevice struct {
	size     uint32
	class    windows.GUID
	instance windows.DEVINST
	reserved uintptr
}

type usbWindowsHub struct {
	path     string
	instance windows.DEVINST
}

func listWindowsUSBHubs() ([]usbWindowsHub, error) {
	list, err := windows.SetupDiGetClassDevsEx(&usbHubInterfaceGUID, "", 0,
		windows.DIGCF_PRESENT|windows.DIGCF_DEVICEINTERFACE, 0, "")
	if err != nil {
		return nil, err
	}
	defer list.Close()
	var hubs []usbWindowsHub
	for index := 0; index < 512; index++ {
		iface := usbSetupInterface{}
		iface.size = uint32(unsafe.Sizeof(iface))
		ok, _, err := usbEnumInterfaces.Call(uintptr(list), 0, uintptr(unsafe.Pointer(&usbHubInterfaceGUID)),
			uintptr(index), uintptr(unsafe.Pointer(&iface)))
		if ok == 0 {
			if !errors.Is(err, windows.ERROR_NO_MORE_ITEMS) {
				return nil, err
			}
			break
		}
		var bytes uint32
		usbInterfaceDetail.Call(uintptr(list), uintptr(unsafe.Pointer(&iface)), 0, 0,
			uintptr(unsafe.Pointer(&bytes)), 0)
		if bytes < 8 || bytes > 8192 {
			continue
		}
		data := make([]byte, bytes)
		// SP_DEVICE_INTERFACE_DETAIL_DATA_W is 8 bytes on x64 and 6 on x86.
		size := uint32(6)
		if unsafe.Sizeof(uintptr(0)) == 8 {
			size = 8
		}
		binary.LittleEndian.PutUint32(data, size)
		device := usbSetupDevice{}
		device.size = uint32(unsafe.Sizeof(device))
		ok, _, _ = usbInterfaceDetail.Call(uintptr(list), uintptr(unsafe.Pointer(&iface)),
			uintptr(unsafe.Pointer(&data[0])), uintptr(bytes), 0, uintptr(unsafe.Pointer(&device)))
		if ok != 0 {
			if path := windowsUSBName(data, 4); path != "" {
				hubs = append(hubs, usbWindowsHub{path, device.instance})
			}
		}
	}
	sort.Slice(hubs, func(i, j int) bool { return windowsUSBHubKey(hubs[i].path) < windowsUSBHubKey(hubs[j].path) })
	return hubs, nil
}

func usbWindowsParent(device windows.DEVINST) (windows.DEVINST, bool) {
	var parent windows.DEVINST
	code, _, _ := getParent.Call(uintptr(unsafe.Pointer(&parent)), uintptr(device), 0)
	return parent, windows.CONFIGRET(code) == windows.CR_SUCCESS
}

func usbWindowsInstance(device windows.DEVINST) string {
	var buf [windows.MAX_DEVICE_ID_LEN]uint16
	code, _, _ := getDeviceID.Call(uintptr(device), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), 0)
	if windows.CONFIGRET(code) != windows.CR_SUCCESS {
		return ""
	}
	return strings.ToUpper(windows.UTF16ToString(buf[:]))
}

type usbPnPDevice struct {
	instance     string
	devinst      windows.DEVINST
	name         string
	service      string
	network      bool
	uniqueSerial bool
}

func readWindowsUSBPnP(hubs []usbWindowsHub) (map[string]usbPnPDevice, map[string][]windows.DEVINST, map[windows.DEVINST]string, error) {
	list, err := windows.SetupDiGetClassDevsEx(nil, "", 0, windows.DIGCF_PRESENT|windows.DIGCF_ALLCLASSES, 0, "")
	if err != nil {
		return nil, nil, nil, err
	}
	defer list.Close()
	drivers := make(map[string]usbPnPDevice)
	ports := make(map[string][]windows.DEVINST)
	names := make(map[windows.DEVINST]string)
	for _, hub := range hubs {
		if parent, ok := usbWindowsParent(hub.instance); ok {
			names[parent] = ""
		}
	}
	for index := 0; ; index++ {
		device, err := list.EnumDeviceInfo(index)
		if errors.Is(err, windows.ERROR_NO_MORE_ITEMS) {
			break
		}
		if err != nil {
			return nil, nil, nil, err
		}
		id, err := list.DeviceInstanceID(device)
		if err != nil {
			continue
		}
		id = strings.ToUpper(id)
		prop := func(key windows.SPDRP) string {
			value, _ := firstWindowsProperty(list, device, key)
			if value == nil {
				return ""
			}
			return *value
		}
		class := prop(windows.SPDRP_CLASS)
		if class == "Ports" {
			if match := usbPortFriendlyName.FindStringSubmatch(prop(windows.SPDRP_FRIENDLYNAME)); match != nil {
				port := strings.ToUpper(match[1])
				ports[port] = append(ports[port], device.DevInst)
			}
		}
		_, isController := names[device.DevInst]
		var driver string
		if strings.HasPrefix(id, `USB\VID_`) {
			driver = strings.ToLower(prop(windows.SPDRP_DRIVER))
		}
		if !isController && driver == "" {
			continue
		}
		name := prop(windows.SPDRP_FRIENDLYNAME)
		if name == "" {
			name = prop(windows.SPDRP_DEVICEDESC)
		}
		if isController {
			names[device.DevInst] = name
		}
		if driver != "" {
			caps, _ := list.DeviceRegistryProperty(device, windows.SPDRP_CAPABILITIES)
			bits, _ := caps.(uint32)
			drivers[driver] = usbPnPDevice{id, device.DevInst, name, prop(windows.SPDRP_SERVICE), class == "Net", bits&0x10 != 0}
		}
	}
	return drivers, ports, names, nil
}

func usbWindowsArrival(device windows.DEVINST) uint64 {
	var value uint64
	var kind uint32
	length := uint32(unsafe.Sizeof(value))
	code, _, _ := usbDevNodeProperty.Call(uintptr(device), uintptr(unsafe.Pointer(&usbLastArrival)),
		uintptr(unsafe.Pointer(&kind)), uintptr(unsafe.Pointer(&value)), uintptr(unsafe.Pointer(&length)), 0)
	if windows.CONFIGRET(code) != windows.CR_SUCCESS || kind != uint32(windows.DEVPROP_TYPE_FILETIME) || length != 8 {
		return 0
	}
	return value
}

// Hub queries use control handles without GENERIC_READ/WRITE, just as the
// previous Windows collector does. COM and device interfaces stay unopened.
func usbHubQuery(handle windows.Handle, function uint32, length uint32, fields ...uint32) []byte {
	data := make([]byte, length)
	for index, field := range fields {
		binary.LittleEndian.PutUint32(data[4*index:], field)
	}
	var used uint32
	ioctl := (0x22 << 16) | function<<2
	if windows.DeviceIoControl(handle, ioctl, &data[0], length, &data[0], length, &used, nil) != nil || used > length {
		return nil
	}
	return data[:used]
}

type windowsUSBPortKey struct {
	hub  string
	port uint16
}

type windowsUSBScanner struct {
	inventory  windowsUSBInventory
	protocols  bool
	drivers    map[string]usbPnPDevice
	hubs       map[string]string
	rootIDs    map[string]int
	visited    map[string]bool
	paths      map[windowsUSBPortKey]string
	companions map[string]windowsUSBPortKey
	portOrder  []string
	devicePath map[windows.DEVINST]string
}

func (s *windowsUSBScanner) scan(path, prefix string, depth int) int {
	key := windowsUSBHubKey(path)
	if depth > 7 || s.visited[key] || len(s.inventory.Devices) >= 4096 {
		return 0
	}
	s.visited[key] = true
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0
	}
	handle, err := windows.CreateFile(name, 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE,
		nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		return 0
	}
	defer windows.CloseHandle(handle)
	info := usbHubQuery(handle, usbHubNodeInfo, 76, 0)
	if len(info) < 7 {
		return 0
	}
	count := int(info[6])
	for port := 1; port <= count && len(s.inventory.Devices) < 4096; port++ {
		position := prefix + strconv.Itoa(port)
		peer := usbHubQuery(handle, usbHubCompanion, 4096, uint32(port))
		if len(peer) >= 18 {
			otherHub, otherPort := decodeWindowsUSBCompanion(peer)
			s.paths[windowsUSBPortKey{key, uint16(port)}] = position
			s.companions[position] = windowsUSBPortKey{otherHub, otherPort}
			s.portOrder = append(s.portOrder, position)
		}
		data := usbHubQuery(handle, usbHubConnection, 512, uint32(port))
		var extension []byte
		if s.protocols || (len(data) >= 35 && binary.LittleEndian.Uint32(data[31:35]) == 1) {
			extension = usbHubQuery(handle, usbHubConnectionV2, 16, uint32(port), 16, 4, 0)
		}
		if rate := decodeWindowsUSBProtocol(extension); s.protocols && rate != 0 {
			s.inventory.PortProtocols[position] = rate
		}
		connection, found := decodeWindowsUSBConnection(data, extension)
		if !found {
			continue
		}
		driver := windowsUSBName(usbHubQuery(handle, usbHubDriverKey, 4096, uint32(port)), 8)
		metadata, known := s.drivers[strings.ToLower(driver)]
		var arrival uint64
		if known {
			arrival = usbWindowsArrival(metadata.devinst)
			s.devicePath[metadata.devinst] = position
		}
		instance := sha256.Sum256([]byte(fmt.Sprintf("%s|%s|%d|%s|%d", key, position, connection.Address, metadata.instance, arrival)))
		device := windowsUSBDevice{Path: position, DeviceNumber: connection.Address,
			Instance: hex.EncodeToString(instance[:12]), USBID: fmt.Sprintf("%04x:%04x", connection.Vendor, connection.Product),
			Product: metadata.name, SpeedMbps: connection.SpeedMbps, SpeedLabel: connection.SpeedLabel,
			Revision: fmt.Sprintf("%04x", connection.Revision), Billboard: connection.USBClass == 0x11,
			Network: []string{}, Drivers: []string{}}
		if metadata.network && metadata.name != "" {
			device.Network = []string{metadata.name}
		}
		if metadata.service != "" {
			device.Drivers = []string{metadata.service}
		}
		if connection.SerialIndex != 0 && metadata.uniqueSerial {
			device.Serial = metadata.instance[strings.LastIndex(metadata.instance, `\`)+1:]
		}
		if depth == 0 {
			bus := s.rootIDs[key]
			device.Connector = position
			if peer, found := s.companions[position]; found && peer.port != 0 {
				other := s.rootIDs[peer.hub]
				if other != 0 && (other < bus || (other == bus && int(peer.port) < port)) {
					device.Connector = fmt.Sprintf("%d-%d", other, peer.port)
				}
			}
		}
		if connection.Hub && device.Product == "" {
			device.Product = "USB Hub"
		}
		index := len(s.inventory.Devices)
		s.inventory.Devices = append(s.inventory.Devices, device)
		if connection.Hub {
			external := windowsUSBName(usbHubQuery(handle, usbHubChildName, 4096, uint32(port)), 8)
			if external != "" {
				childKey := windowsUSBHubKey(external)
				child := s.hubs[childKey]
				if child == "" {
					child = `\\.\` + childKey
				}
				ports := s.scan(child, position+".", depth+1)
				s.inventory.Devices[index].HubPorts = ports
			}
		}
	}
	return count
}

func windowsUSB(protocols bool) (windowsUSBInventory, error) {
	inventory := windowsUSBInventory{Buses: []windowsUSBBus{}, Devices: []windowsUSBDevice{},
		Controllers: make(map[int]string), SerialPorts: make(map[string]string), PortProtocols: make(map[string]int)}
	hubs, err := listWindowsUSBHubs()
	if err != nil {
		return inventory, err
	}
	drivers, ports, names, err := readWindowsUSBPnP(hubs)
	if err != nil {
		return inventory, err
	}
	scanner := windowsUSBScanner{inventory: inventory, protocols: protocols, drivers: drivers,
		hubs: make(map[string]string), rootIDs: make(map[string]int), visited: make(map[string]bool),
		paths: make(map[windowsUSBPortKey]string), companions: make(map[string]windowsUSBPortKey),
		devicePath: make(map[windows.DEVINST]string)}
	var roots []usbWindowsHub
	for _, hub := range hubs {
		key := windowsUSBHubKey(hub.path)
		scanner.hubs[key] = hub.path
		if strings.HasPrefix(usbWindowsInstance(hub.instance), `USB\ROOT_HUB`) {
			roots = append(roots, hub)
			scanner.rootIDs[key] = len(roots)
		}
	}
	for index, root := range roots {
		index++
		var controller, name string
		if parent, ok := usbWindowsParent(root.instance); ok {
			controller, name = usbWindowsInstance(parent), names[parent]
		}
		scanner.inventory.Controllers[index] = controller
		if count := scanner.scan(root.path, strconv.Itoa(index)+"-", 0); count != 0 {
			scanner.inventory.Buses = append(scanner.inventory.Buses, windowsUSBBus{index, name, count})
		}
	}
	if protocols {
		for _, path := range scanner.portOrder {
			peer := scanner.companions[path]
			if other := scanner.paths[peer]; other != "" {
				rates := scanner.inventory.PortProtocols
				if rate := max(rates[path], rates[other]); rate != 0 {
					rates[path], rates[other] = rate, rate
				}
			}
		}
	}
	for port, candidates := range ports {
		if len(candidates) != 1 {
			continue
		}
		device := candidates[0]
		for range 8 {
			if path := scanner.devicePath[device]; path != "" {
				scanner.inventory.SerialPorts[port] = path
				break
			}
			parent, ok := usbWindowsParent(device)
			if !ok {
				break
			}
			device = parent
		}
	}
	return scanner.inventory, nil
}
