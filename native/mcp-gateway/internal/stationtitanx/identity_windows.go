package stationtitanx

import "golang.org/x/sys/windows/registry"

func machineIdentity() []byte {
	key, e := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Cryptography`, registry.QUERY_VALUE|registry.WOW64_64KEY)
	if e != nil {
		return nil
	}
	defer key.Close()
	id, _, e := key.GetStringValue("MachineGuid")
	if e != nil {
		return nil
	}
	return []byte(id)
}
