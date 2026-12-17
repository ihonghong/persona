package meetingwire

// SettingBookings is the manager's setting that keeps the owner's meeting bookings (a list, internal/meetings), and
// SealedBookingFields the fields of each sealed with the manager's secret.key (db.SealedSettings re-seals them on a key
// rotation): the meeting's passcode.
const SettingBookings = "meetings.bookings"

// SealedBookingFields are the sealed fields of a kept booking.
var SealedBookingFields = []string{"passcode_enc"}
