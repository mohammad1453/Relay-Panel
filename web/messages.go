package web

// messages holds every sentence the panel shows for a code: statuses,
// green "done" messages and red errors that say what to do next. Unknown
// codes show a general message so internal names never reach the page.
var messages = map[string]string{
	// Statuses
	"active": "Active", "disabled": "Off", "expired": "Expired", "suspended": "Suspended", "online": "Online", "offline": "Offline",
	"setting_up": "Setting up", "updating": "Updating", "deleting": "Deleting", "out_of_data": "Out of data", "expiring": "Expiring soon",
	"no_plan": "No plan", "plan_expired_tag": "Plan ended", "pending": "Waiting",
	"unknown": "Not in 3X-UI", "approved": "Approved", "declined": "Declined",

	// Done (green)
	"saved": "Changes saved.", "synced": "Sync finished.",
	"customer_created": "Customer created. Usage and online status show up within a minute.",
	"customer_waiting": "Sent to 3X-UI. Relay is confirming it; this usually takes under a minute.",
	"customer_updated": "Customer updated.", "customer_deleted": "Customer deleted.", "usage_reset": "Usage reset to 0.",
	"accepted": "Relay now uses the values from 3X-UI.", "undone": "The previous values are back in 3X-UI.",
	"marked_done": "Marked as done.", "still_waiting": "3X-UI does not show the change yet. Relay keeps checking.",
	"change_cancelled": "The unfinished change was cancelled.",
	"password_changed": "Password changed. Other devices were signed out.", "must_change": "Please choose your own password before you continue.",
	"reseller_created": "Reseller created.", "reseller_deleted": "Reseller and their customers were deleted.",
	"plan_renewed": "New plan started.", "plan_changed": "Plan updated.",
	"request_sent": "Request sent. The admin has been told.", "request_approved_msg": "Request approved; the plan was topped up.",
	"request_declined_msg": "Request declined.", "telegram_unlinked": "Telegram disconnected.",
	"telegram_test_sent": "Test message sent. Check Telegram.", "backup_sent": "Backup sent to your Telegram.",
	"xui_saved": "Connected to 3X-UI and saved.",

	// Errors (red)
	"error":                   "Something went wrong. Please try again.",
	"invalid_login":           "Wrong username or password, or too many attempts. Wait a few minutes and try again.",
	"forbidden":               "You don't have access to this.",
	"not_found":               "This item does not exist or was deleted.",
	"session_expired":         "Your session expired. Please try again.",
	"too_large":               "The form was too large to send.",
	"rate_limited":            "You're going too fast. Wait a minute and try again.",
	"invalid_input":           "Some values are not valid. Check the form and try again.",
	"invalid_volume":          "Enter a data amount above 0 GB.",
	"invalid_expiry":          "Enter how long the service lasts: at least 1 hour, at most 3650 days.",
	"bulk_never_ends":         "never ends, so there is nothing to add time to",
	"invalid_days":            "Days must be a number from 0 to 3650.",
	"invalid_identifier":      "Use 2–64 characters: letters, numbers, dot, dash, underscore or @. No spaces.",
	"invalid_tag":             "Use 2–64 characters: letters, numbers, dot, dash or underscore. \"RelayPanel\" is reserved.",
	"tag_conflict":            "Another reseller already uses this group tag.",
	"insufficient_quota":      "Not enough data left in the plan for this.",
	"plan_expired":            "This plan has ended, so sales and changes are paused. Ask the admin to renew it.",
	"plan_below_sold":         "The plan can't be smaller than what is already sold.",
	"inbound_denied":          "One of the chosen inbounds is not allowed for this reseller.",
	"inbound_unavailable":     "One of the chosen inbounds is turned off or was removed in 3X-UI. Pick another one.",
	"no_inbound":              "Pick at least one inbound.",
	"identity_conflict":       "This name, UUID, password or subscription ID is already used by another customer.",
	"mixed_protocols":         "All chosen inbounds must use the same protocol.",
	"single_inbound":          "Your 3X-UI allows each customer on one inbound only. Pick one (or update 3X-UI to 3.1 or newer).",
	"password_policy":         "Enter a password (up to 256 characters).",
	"admin_password_policy":   "The admin password must be 12 to 256 characters long.",
	"wrong_password":          "The current password is wrong.",
	"remote_unavailable":      "Can't reach 3X-UI right now. Nothing was changed; try again in a moment.",
	"remote_unconfigured":     "The 3X-UI connection is not set up yet (Settings).",
	"remote_auth":             "3X-UI refused the sign-in. Check the 3X-UI token or password in Settings.",
	"remote_rejected":         "3X-UI refused the change. Try again, or check 3X-UI.",
	"remote_schema":           "3X-UI sent an answer Relay doesn't understand. Update Relay.",
	"remote_not_found":        "This 3X-UI doesn't have the feature Relay asked for. Update 3X-UI or Relay.",
	"reconcile_required":      "This customer is still being updated in 3X-UI. Wait a minute and try again.",
	"remote_missing":          "This customer no longer exists in 3X-UI.",
	"remote_changed":          "This customer was changed directly in 3X-UI. The admin needs to review it first.",
	"remote_changed_taken":    "This customer was just changed directly in 3X-UI, so Relay took those values first. Check the form and save again.",
	"remote_identity":         "This customer was replaced in 3X-UI. The admin needs to review it first.",
	"suspension_pending":      "This reseller is suspended (or being turned back on). Try again in a minute.",
	"undo_unavailable":        "There is nothing to undo for this customer any more.",
	"sync_busy":               "A sync is already running. Try again in a few seconds.",
	"sync_too_soon":           "Sync ran a moment ago. Wait a few seconds.",
	"reseller_delete_partial": "Some customers could not be deleted from 3X-UI, so the reseller was kept. Try again when 3X-UI is reachable.",
	"request_pending":         "You already have a request waiting for the admin.",
	"request_decided":         "This request was already answered.",
	"telegram_off":            "The Telegram bot is off. The admin can turn it on in Settings.",
	"telegram_unreachable":    "Relay can't reach Telegram with this token. Check the token.",
	"telegram_not_linked":     "Connect your own Telegram on the Account page first.",
	"telegram_bad_token":      "This doesn't look like a bot token. It looks like 123456789:AAE…",
	"invalid_time":            "Use a time like 04:00.",
	"invalid_sub_url":         "Enter a full address starting with https:// (or http://), e.g. https://sub.example.com/i/",
	"invalid_xui_url":         "Enter the 3X-UI address with its web path, e.g. http://127.0.0.1:2053/abc/",
	"xui_needs_https":         "3X-UI on another server needs an https:// address. If it runs on this server, use http://127.0.0.1:PORT/PATH/",
	"bulk_nothing":            "Nothing to change for these customers.",
	"bulk_none":               "Tick at least one customer.",
	"reset_expired":           "This customer's time has ended. Add time first, then reset the usage.",
	"nothing_to_reset":        "This customer hasn't used any data yet, so there is nothing to reset.",
	"bulk_unlimited":          "has no data limit",
	"invalid_log_days":        "Keep the log between 7 and 3650 days.",
	"backup_failed":           "The backup could not be sent. Check the Telegram settings and try again.",

	// Bulk reasons
	"bulk_missing":         "not found in 3X-UI",
	"bulk_owner_suspended": "the reseller is suspended", "bulk_plan_expired": "the reseller's plan has ended",
	"bulk_already": "already like that", "bulk_different_protocol": "uses a different protocol",
	"bulk_not_on_inbound": "isn't on these inbounds", "bulk_last_inbound": "would have no inbound left",
	"bulk_inbound_denied": "the reseller may not use this inbound", "bulk_confirming": "3X-UI is confirming",
	"bulk_interrupted": "not changed (Relay restarted)",
}

// translate turns a code into a sentence.
func translate(code string) string {
	if code == "" {
		return ""
	}
	if m, ok := messages[code]; ok {
		return m
	}
	return messages["error"]
}

func known(code string) bool { _, ok := messages[code]; return ok }
