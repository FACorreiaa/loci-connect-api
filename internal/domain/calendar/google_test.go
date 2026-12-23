package calendar

import (
	"testing"

	"github.com/stretchr/testify/assert"
	gcal "google.golang.org/api/calendar/v3"
)

func TestFindCalendar(t *testing.T) {
	personal := &gcal.CalendarListEntry{Id: "p", Summary: "Personal"}
	old := &gcal.CalendarListEntry{Id: "old", Summary: "Loci"}
	current := &gcal.CalendarListEntry{Id: "new", Summary: "Lugarly"}

	assert.Empty(t, findCalendar([]*gcal.CalendarListEntry{personal}))
	assert.Equal(t, "old", findCalendar([]*gcal.CalendarListEntry{personal, old}),
		"a calendar made before the rename is reused, not duplicated")
	assert.Equal(t, "new", findCalendar([]*gcal.CalendarListEntry{old, current}))
}
