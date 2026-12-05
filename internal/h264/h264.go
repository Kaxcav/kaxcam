package h264

import "bytes"

// AUD is the H.264 Access Unit Delimiter NAL unit appended after each AU
// so ffmpeg's h264 parser emits frames immediately without waiting for the next AU.
var AUD = []byte{0x00, 0x00, 0x00, 0x01, 0x09, 0xF0}

// IsKeyframe reports whether the Annex B access unit contains an IDR slice (NAL unit type 5).
func IsKeyframe(au []byte) bool {
	n := len(au)
	for i := 0; i+3 < n; {
		if au[i] == 0 && au[i+1] == 0 {
			if au[i+2] == 1 {
				if au[i+3]&0x1F == 5 {
					return true
				}
				i += 4
				continue
			}
			if i+4 < n && au[i+2] == 0 && au[i+3] == 1 {
				if au[i+4]&0x1F == 5 {
					return true
				}
				i += 5
				continue
			}
		}
		i++
	}
	return false
}

// StripLeadingAUD removes any leading Access Unit Delimiter (NAL type 9) from au.
func StripLeadingAUD(au []byte) []byte {
	for len(au) > 0 {
		hdrIdx := -1
		if len(au) >= 5 && au[0] == 0 && au[1] == 0 && au[2] == 0 && au[3] == 1 {
			hdrIdx = 4
		} else if len(au) >= 4 && au[0] == 0 && au[1] == 0 && au[2] == 1 {
			hdrIdx = 3
		}
		if hdrIdx < 0 || au[hdrIdx]&0x1F != 9 {
			return au
		}
		rest := au[hdrIdx+1:]
		next := bytes.Index(rest, []byte{0x00, 0x00, 0x01})
		if next < 0 {
			return nil
		}
		if next > 0 && rest[next-1] == 0 {
			next--
		}
		au = rest[next:]
	}
	return au
}
