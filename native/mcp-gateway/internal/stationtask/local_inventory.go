//go:build decklab_registry_slice

package stationtask

import "context"

// DisplayLeases returns the public owners for one terminal, or the entire
// directory when serial is empty. Project expired owners as recovering. Only
// the writer can persist the fence, issue a proof or authorize a write.
func (r *LocalRegistry) DisplayLeases(ctx context.Context, serial string) (map[string]LeaseReply, error) {
	return readLocal(ctx, r, "device-owners", func(ctx context.Context, db journalReader) (map[string]LeaseReply, error) {
		filter := " WHERE state!='released'"
		var args []any
		if serial != "" {
			filter += " AND serial=?"
			args = []any{serial, serial}
		}
		rows, err := db.QueryContext(ctx, `
			SELECT serial,'' AS channel,'' AS connection_id,id,actor,client_id,'' AS session_name,generation,state,expires
			FROM board_input_owners`+filter+`
			UNION ALL
			SELECT serial,channel,connection_id,id,actor,client_id,session_name,generation,state,expires
			FROM channel_input_owners`+filter+` ORDER BY serial,channel,generation`, args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		owners := make(map[string]LeaseReply)
		now := desktopJournalTime()
		for rows.Next() {
			var sn string
			var row boardLeaseRow
			if err := rows.Scan(&sn, &row.channel, &row.connection, &row.ID, &row.Actor, &row.Client, &row.sessionName,
				&row.Generation, &row.State, &row.expires); err != nil {
				return nil, err
			}
			if row.State == "active" && row.expires <= now {
				row.State = "recovery"
			}
			status := owners[sn]
			if row.channel == "" {
				status.InputOwner = publicBoardLease(sn, &row)
			} else {
				if status.ChannelOwners == nil {
					status.ChannelOwners = make(map[string][]*LeaseOwner)
				}
				status.ChannelOwners[row.channel] = append(status.ChannelOwners[row.channel], publicBoardLease(sn, &row))
			}
			owners[sn] = status
		}
		return owners, rows.Err()
	})
}

type DisplayLogin struct {
	FlashOS boardFlashOS
	Login   terminalLoginMetadata
}

func (r *LocalRegistry) DisplayLoginFor(ctx context.Context, serial string) (DisplayLogin, error) {
	if !validRegistrySerial(serial) {
		return DisplayLogin{}, invalidTerminalJournal
	}
	return readLocal(ctx, r, "device-login", func(ctx context.Context, db journalReader) (DisplayLogin, error) {
		os, err := lookupLatestFlashOS(ctx, db, serial)
		if err != nil {
			return DisplayLogin{}, err
		}
		login, err := readTerminalLoginMetadata(ctx, db, serial)
		return DisplayLogin{FlashOS: *os, Login: login}, err
	})
}

// DisplayLogins reads only non-secret metadata. Drive the flash query from
// flash_details so thousands of unrelated commands are never walked per board.
func (r *LocalRegistry) DisplayLogins(ctx context.Context) (map[string]DisplayLogin, error) {
	return readLocal(ctx, r, "device-logins", func(ctx context.Context, db journalReader) (map[string]DisplayLogin, error) {
		rows, err := db.QueryContext(ctx, `
			SELECT b.serial,json_extract(f.document,'$.system_os'),t.updated
			FROM flash_details AS f
			CROSS JOIN tasks AS t ON t.id=f.task_id
			CROSS JOIN task_board_targets AS b ON b.task_id=t.id
			WHERE `+latestFlashOSFilter+` ORDER BY t.created DESC,t.id DESC`)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		logins := make(map[string]DisplayLogin)
		for rows.Next() {
			var sn string
			var os boardFlashOS
			if err := rows.Scan(&sn, &os.Family, &os.Updated); err != nil {
				return nil, err
			}
			if _, found := logins[sn]; !found {
				logins[sn] = DisplayLogin{FlashOS: os}
			}
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		rows, err = db.QueryContext(ctx, `SELECT s.serial,s.ssh_user,s.revision FROM ssh_credentials s
			WHERE NOT EXISTS(SELECT 1 FROM identity_conflicts c WHERE c.serial=s.serial)`)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var sn string
			var login terminalLoginMetadata
			if err := rows.Scan(&sn, &login.User, &login.Revision); err != nil {
				return nil, err
			}
			login.Saved = true
			item := logins[sn]
			item.Login = login
			logins[sn] = item
		}
		return logins, rows.Err()
	})
}

// A USB observation can refer to a retired attachment. This lookup is for
// displaying that link only. Session admission checks identity on the writer.
func (r *LocalRegistry) DisplayIdentity(ctx context.Context, serial, connection string) (bool, error) {
	if !validRegistrySerial(serial) || !validTerminalConnection(connection) {
		return false, invalidTerminalJournal
	}
	return readLocal(ctx, r, "usb-identity", func(ctx context.Context, db journalReader) (bool, error) {
		return terminalIdentityProof(ctx, db, serial, connection)
	})
}
