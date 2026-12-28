import AppKit

// Exercise the actual menu command path without registering a service or
// sending an action to the current user's launchd domain.
extension CheckGUI {
    static func serviceActions(_ home: URL, root: Data) throws {
        let station = Station(home: home)
        try fm.createDirectory(at: station.root, withIntermediateDirectories: true)
        try fm.createDirectory(at: station.data.appendingPathComponent(".macos"), withIntermediateDirectories: true)
        let script = #"""
        #!/bin/sh
        set -eu
        hash=$(shasum -a 256 "$HOME/Applications/DeckLab Station/bundle-manifest.json" | cut -d' ' -f1)
        state=untrusted
        if [ -f "$HOME/approved" ]; then state=present; fi
        case "$*" in
            "service status")
                if [ -f "$HOME/started" ]; then running=true; else running=false; fi
                printf '{"installed":true,"version":"1.0.1","login_item":true,"manifest_sha256":"%s","url":"http://127.0.0.1:4321/","running":%s,"https_root_ca":"%s"}\n' "$hash" "$running" "$state" ;;
            "service check-https"|"service check-https --install-missing")
                echo "$*" >> "$HOME/checks"
                printf '{"manifest_sha256":"%s","state":"%s","repair_sha256":"%s"}\n' "$hash" "$state" "$(cat "$HOME/pin")" ;;
            "service start")
                echo start >> "$HOME/requests"
                touch "$HOME/started"
                exit 1 ;;
            "service stop")
                echo stop >> "$HOME/requests"
                if [ -f "$HOME/busy" ]; then exit 1; fi
                rm "$HOME/started"
                if [ -f "$HOME/unconfirmed" ]; then exit 1; fi ;;
            *) exit 2 ;;
        esac
        """#
        let tool = station.root.appendingPathComponent("decklab")
        try Data(script.utf8).write(to:tool)
        try fm.setAttributes([.posixPermissions: 0o700], ofItemAtPath:tool.path)
        let manifest = station.root.appendingPathComponent("bundle-manifest.json")
        try JSONSerialization.data(withJSONObject:["files":["decklab":["sha256":try digest(tool)]]]).write(to:manifest)
        let record = ["current":["slot":station.root.lastPathComponent, "sha256":try digest(manifest)]]
        try JSONSerialization.data(withJSONObject:record).write(to:station.data.appendingPathComponent(".macos/installation.json"))
        let initial = try station.current()
        try check(initial.running == false && initial.address == nil, "stopped station does not advertise URL")
        let running = try station.change(.start, from:initial)
        try check(running.address?.port == 4321, "lost start reply reconciled")
        try refuse("duplicate start on stale state") { try station.change(.start, from:initial) }
        let busy = home.appendingPathComponent("busy")
        try Data().write(to:busy)
        try refuse("busy stop") { try station.change(.stop, from:running) }
        try check(try station.current() == running, "busy service stayed up")
        try fm.removeItem(at:busy)
        let unconfirmed = home.appendingPathComponent("unconfirmed")
        try Data().write(to:unconfirmed)
        try refuse("stop not confirmed even when process disappears") { try station.change(.stop, from:running) }
        try fm.removeItem(at:unconfirmed)
        try Data().write(to:home.appendingPathComponent("started"))
        try check(try station.change(.stop, from:running) == initial, "explicit stop after reading back")
        try trustActions(station, root: root, manifest: digest(manifest))
        try Data("changed".utf8).write(to:tool)
        try refuse("replaced binary") { try station.current() }
        try check(try String(contentsOf:home.appendingPathComponent("requests"),encoding:.utf8) == "start\nstop\nstop\nstop\n",
                  "one dispatch per decision")
    }
}
