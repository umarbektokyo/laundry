package main

import (
	"errors"
	"testing"
	"time"
)

// Snippets trimmed from real site responses.

const findHTML = `<div id="SelectBlocks"><div topay='0' name='24|2026-12-06|07:00:00|07:59' id='CalendarObjectTijdsBlokNotBooked' class='DivCalendarObjectTijdsBlokNotBooked .BtnSelect'>
				<span class='TijdsBlokTijd'>07:00 - 07:59</span>
				<span class='TijdsBlokVrij'>Available for booking:2 </span>
				<span class='TijdsBlokDeliveryPrice'>Pay on delivery : &euro; 2.00</span>
				</div>
				<div id='CalendarObjectTijdsBlokBooked' class='BookedNotByYou' rel='ObjID24'>
				<span class='TijdsBlokTijd'>08:00 - 08:59</span>
				<span class='TijdsBlokNaam'>Not Available for booking</span>
				<span class='TijdsBlokExtra'></span>
				</div><div id='CalendarObjectTijdsBlokBooked' class='BookedByYou' name='8337700'>
				<span class='TijdsBlokTijd'>09:00 - 09:59</span>
				<span class='TijdsBlokNaam'>You</span>
				</div></div>`

const notOpenHTML = `<input type="text" id="date" name="Start_Date" value="08-12-2026" size="12">
  </FORM></div>
In advance you can book a maximum of 2 days!`

const mainHTML = `<div id="BookingTable"> <table class="ColorTable" border="0" width="100%">
	<tr><th align='center'><p class='TxtHeader'>Date</p></th></tr>
				<tr>
				<!--
				<td class='link' onclick='RemoveBooking(8337699)' align='center'><i class='fa fa-times'></i></td>
				-->
				<td align='center'><p class=''>05-12</p></td>
				<td align='center'><p class=''>12:04->12:44</p></td>
				<!--
				<td class='link' onclick='RemoveBooking(8337699)' align='center'><p class=''>8295788</p></td>
				-->
				<td align='center'><p class=''>DELFT RONT</p></td>
				<td align='center'><p class='BookingBusy'>Dryer</p></td>
				</tr>
				<tr>
				<td align="center"><p class="">07-12</p></td>
				<!-- RemoveBooking(8337800) -->
				<td align="center"><p class="">10:00-&gt;10:59</p></td>
				<td align="center"><p class="">DELFT RONT</p></td>
				<td align="center"><p class="BookingReady">Washing Mach.</p></td>
				</tr></table></div>`

const bounceHTML = `/*END JAVASCRIPT FUNCTIONS*/ </script><script>
				window.location.href = 'index.html';
			</script>`

func TestParseSlots(t *testing.T) {
	s, err := parseSlots(findHTML)
	if err != nil {
		t.Fatal(err)
	}
	if len(s) != 3 {
		t.Fatalf("got %d slots: %+v", len(s), s)
	}
	if s[0].State != SlotFree || s[0].Hour != 7 || s[0].Available != 2 || s[0].Value != "24|2026-12-06|07:00:00|07:59" || s[0].Price != "2.00" {
		t.Errorf("free slot: %+v", s[0])
	}
	if s[1].State != SlotTaken || s[1].Hour != 8 {
		t.Errorf("taken slot: %+v", s[1])
	}
	if s[2].State != SlotMine || s[2].ResNr != "8337700" {
		t.Errorf("own slot: %+v", s[2])
	}
	if _, err := parseSlots(notOpenHTML); !errors.Is(err, ErrNotOpen) {
		t.Errorf("want ErrNotOpen, got %v", err)
	}
}

func TestParseBookings(t *testing.T) {
	setLoc(time.UTC)
	b := parseBookings(mainHTML, time.Date(2026, 12, 5, 21, 0, 0, 0, time.UTC))
	if len(b) != 2 {
		t.Fatalf("got %+v", b)
	}
	want := Booking{ID: "8337699", Date: "2026-12-05", Start: "12:04", End: "12:44", Place: "DELFT RONT", Machine: "Dryer", Status: "BookingBusy"}
	if b[0] != want {
		t.Errorf("got %+v\nwant %+v", b[0], want)
	}
	if b[1].ID != "8337800" || b[1].Start != "10:00" || b[1].End != "10:59" || b[1].Status != "BookingReady" {
		t.Errorf("second: %+v", b[1])
	}
}

func TestInferDateYearWrap(t *testing.T) {
	if d := inferDate("02-01", time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)); d != "2027-01-02" {
		t.Error(d)
	}
	if d := inferDate("30-12", time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)); d != "2026-12-30" {
		t.Error(d)
	}
}

func TestLoginDetection(t *testing.T) {
	if !isLoginPage(bounceHTML) {
		t.Error("expired-session redirect not detected")
	}
	if isLoginPage(findHTML) || isLoginPage(mainHTML+`<div id="BtnLogout"></div>`) {
		t.Error("false positive")
	}
}

func TestNextOpen(t *testing.T) {
	setLoc(time.UTC)
	s := &Scheduler{cfg: SchedulerConfig{OpenTime: 0, DaysAhead: 2, Window: 90 * time.Second}}
	open, target := s.NextOpen(time.Date(2026, 12, 5, 21, 41, 0, 0, time.UTC))
	if !open.Equal(time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)) || target.Format("2006-01-02") != "2026-12-08" {
		t.Errorf("open %v target %v", open, target)
	}
	// still inside the window just after midnight -> today's opening
	open, _ = s.NextOpen(time.Date(2026, 12, 6, 0, 0, 30, 0, time.UTC))
	if open.Day() != 6 {
		t.Errorf("open %v", open)
	}
}

func TestParseBalance(t *testing.T) {
	for in, want := range map[string]int{
		`<span class='BalanceAmount'>&#8364; <span id='LblUserCredits'>13,00</span></span>`: 1300,
		`<span id="LblUserCredits">1.234,5</span>`:                                          123450,
		`<span id='LblUserCredits'>-2,00</span>`:                                            -200,
	} {
		if got, ok := parseBalance(in); !ok || got != want {
			t.Errorf("%s: got %d %v, want %d", in, got, ok, want)
		}
	}
	if _, ok := parseBalance("<div>nothing</div>"); ok {
		t.Error("found a balance in nothing")
	}
}

func TestLoginRedirect(t *testing.T) {
	m := reJSRedirect.FindStringSubmatch(`<script> document.location = '../StartSite.php?ID=1-2-3&UserID=a@b.c'; </script>`)
	if m == nil || m[1] != "../StartSite.php?ID=1-2-3&UserID=a@b.c" {
		t.Errorf("got %v", m)
	}
}
