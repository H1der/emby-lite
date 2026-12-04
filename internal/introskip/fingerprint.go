package introskip

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"math/bits"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"emby-lite/internal/model"
)

const (
	fpSampleRate    = 8000
	fpWindowSize    = 2048 // 256 ms
	fpHopSize       = 1024 // 128 ms
	fpNumBands      = 33   // produces 32 differential bits per frame
	fpMinFreqHz     = 300.0
	fpMaxFreqHz     = 3000.0
	fpCacheMagic    = "ELFP"
	fpFrameSeconds  = float64(fpHopSize) / float64(fpSampleRate) // 0.128s
	fpMinIntroSecs  = 15.0
	fpMinBitAgree   = 23   // >= 23/32 (~71.9%) bit agreement per frame (random chance = 16/32)
	fpMaxGapFrames  = 16   // tolerate up to ~2s brief dips inside an intro
)

// FingerprintMatch describes a matched intro interval between two episodes.
type FingerprintMatch struct {
	StartA     float64
	EndA       float64
	StartB     float64
	EndB       float64
	Confidence float64
}

// SeasonScanStats summarizes a season audio-fingerprint scan pass.
type SeasonScanStats struct {
	SeriesID        string `json:"series_id"`
	SeasonNum       int    `json:"season_num"`
	EpisodesTotal   int    `json:"episodes_total"`
	Fingerprinted   int    `json:"fingerprinted"`
	MatchedEpisodes int    `json:"matched_episodes"`
	SkippedReason   string `json:"skipped_reason,omitempty"`
}

var (
	hannWindow  []float64
	bandEdges   []int
)

func init() {
	hannWindow = make([]float64, fpWindowSize)
	for i := 0; i < fpWindowSize; i++ {
		hannWindow[i] = 0.5 * (1.0 - math.Cos(2.0*math.Pi*float64(i)/float64(fpWindowSize-1)))
	}
	bandEdges = make([]int, fpNumBands+1)
	ratio := math.Pow(fpMaxFreqHz/fpMinFreqHz, 1.0/float64(fpNumBands))
	freq := fpMinFreqHz
	for b := 0; b <= fpNumBands; b++ {
		bin := int(math.Round(freq * float64(fpWindowSize) / float64(fpSampleRate)))
		if bin < 1 {
			bin = 1
		}
		if bin >= fpWindowSize/2 {
			bin = fpWindowSize/2 - 1
		}
		bandEdges[b] = bin
		freq *= ratio
	}
	// Ensure monotonic non-empty bins.
	for b := 1; b <= fpNumBands; b++ {
		if bandEdges[b] <= bandEdges[b-1] {
			bandEdges[b] = bandEdges[b-1] + 1
		}
	}
}

// ExtractFingerprintFromPCM computes a compact 32-bit Haitsma-Kalker spectral-difference
// audio fingerprint sequence from 8kHz mono 16-bit PCM samples.
func ExtractFingerprintFromPCM(samples []int16) []uint32 {
	if len(samples) < fpWindowSize+fpHopSize {
		return nil
	}
	numFrames := (len(samples)-fpWindowSize)/fpHopSize + 1
	if numFrames < 2 {
		return nil
	}

	re := make([]float64, fpWindowSize)
	im := make([]float64, fpWindowSize)
	prevBands := make([]float64, fpNumBands)
	curBands := make([]float64, fpNumBands)
	out := make([]uint32, 0, numFrames-1)

	for f := 0; f < numFrames; f++ {
		base := f * fpHopSize
		for i := 0; i < fpWindowSize; i++ {
			re[i] = (float64(samples[base+i]) / 32768.0) * hannWindow[i]
			im[i] = 0
		}
		fftRadix2(re, im)

		for b := 0; b < fpNumBands; b++ {
			lo, hi := bandEdges[b], bandEdges[b+1]
			var sum float64
			for k := lo; k < hi && k < fpWindowSize/2; k++ {
				sum += re[k]*re[k] + im[k]*im[k]
			}
			curBands[b] = math.Log(sum + 1e-12)
		}

		if f > 0 {
			var fp uint32
			for b := 0; b < 32; b++ {
				diff := (curBands[b] - curBands[b+1]) - (prevBands[b] - prevBands[b+1])
				if diff > 0 {
					fp |= 1 << uint(b)
				}
			}
			out = append(out, fp)
		}
		copy(prevBands, curBands)
	}
	return out
}

// fftRadix2 performs an in-place Cooley-Tukey radix-2 FFT (len(re) must be a power of 2).
func fftRadix2(re, im []float64) {
	n := len(re)
	// Bit-reversal permutation
	for i, j := 1, 0; i < n; i++ {
		bit := n >> 1
		for ; j&bit != 0; bit >>= 1 {
			j ^= bit
		}
		j ^= bit
		if i < j {
			re[i], re[j] = re[j], re[i]
			im[i], im[j] = im[j], im[i]
		}
	}
	for size := 2; size <= n; size <<= 1 {
		half := size >> 1
		angle := -2.0 * math.Pi / float64(size)
		wStepRe := math.Cos(angle)
		wStepIm := math.Sin(angle)
		for i := 0; i < n; i += size {
			wRe, wIm := 1.0, 0.0
			for j := 0; j < half; j++ {
				uRe, uIm := re[i+j], im[i+j]
				vRe := re[i+j+half]*wRe - im[i+j+half]*wIm
				vIm := re[i+j+half]*wIm + im[i+j+half]*wRe
				re[i+j] = uRe + vRe
				im[i+j] = uIm + vIm
				re[i+j+half] = uRe - vRe
				im[i+j+half] = uIm - vIm
				nextRe := wRe*wStepRe - wIm*wStepIm
				wIm = wRe*wStepIm + wIm*wStepRe
				wRe = nextRe
			}
		}
	}
}

// FindCommonIntroSegment aligns two episode audio fingerprints and locates the strongest
// contiguous matching intro segment within [minSecs, maxSecs].
func FindCommonIntroSegment(fpA, fpB []uint32, minSecs, maxSecs float64) (FingerprintMatch, bool) {
	if minSecs <= 0 {
		minSecs = fpMinIntroSecs
	}
	if maxSecs <= minSecs {
		maxSecs = 180
	}
	minFrames := int(math.Round(minSecs / fpFrameSeconds))
	maxFrames := int(math.Round(maxSecs / fpFrameSeconds))
	if len(fpA) < minFrames || len(fpB) < minFrames {
		return FingerprintMatch{}, false
	}

	// Pass 1: score candidate lags using coarse stride-2 sampling to narrow down top candidate lags quickly.
	type lagScore struct {
		lag   int
		score int
	}
	maxLag := len(fpB) - minFrames
	minLag := -(len(fpA) - minFrames)

	topLags := make([]lagScore, 0, 12)
	for lag := minLag; lag <= maxLag; lag++ {
		startA := 0
		if lag < 0 {
			startA = -lag
		}
		endA := len(fpA)
		if len(fpB)-lag < endA {
			endA = len(fpB) - lag
		}
		if endA-startA < minFrames {
			continue
		}

		// Coarse scan (stride 2) counting strong bit matches.
		hits := 0
		for i := startA; i < endA; i += 2 {
			agree := 32 - bits.OnesCount32(fpA[i]^fpB[i+lag])
			if agree >= fpMinBitAgree {
				hits++
			}
		}
		if hits < minFrames/4 {
			continue
		}
		if len(topLags) < 12 {
			topLags = append(topLags, lagScore{lag: lag, score: hits})
			sort.Slice(topLags, func(a, b int) bool { return topLags[a].score > topLags[b].score })
		} else if hits > topLags[len(topLags)-1].score {
			topLags[len(topLags)-1] = lagScore{lag: lag, score: hits}
			sort.Slice(topLags, func(a, b int) bool { return topLags[a].score > topLags[b].score })
		}
	}

	// Pass 2: exact 1-frame contiguous run extraction on the top candidate lags.
	var best FingerprintMatch
	var bestScore float64
	found := false

	for _, cand := range topLags {
		lag := cand.lag
		startA := 0
		if lag < 0 {
			startA = -lag
		}
		endA := len(fpA)
		if len(fpB)-lag < endA {
			endA = len(fpB) - lag
		}

		runStart := -1
		lastGood := -1
		gap := 0
		sumAgree := 0
		goodFrames := 0
		pendingStart := -1
		pendingStreak := 0
		pendingSum := 0

		flushRun := func() {
			if runStart < 0 || lastGood < runStart {
				return
			}
			length := lastGood - runStart + 1
			if length >= minFrames && length <= maxFrames {
				avgAgree := float64(sumAgree) / float64(length*32)
				conf := avgAgree
				// Prefer both high agreement and realistic intro length.
				score := float64(goodFrames) * avgAgree
				if avgAgree >= 0.72 && score > bestScore {
					bestScore = score
					best = FingerprintMatch{
						StartA:     float64(runStart) * fpFrameSeconds,
						EndA:       float64(lastGood+1) * fpFrameSeconds,
						StartB:     float64(runStart+lag) * fpFrameSeconds,
						EndB:       float64(lastGood+1+lag) * fpFrameSeconds,
						Confidence: math.Min(0.99, conf),
					}
					found = true
				}
			}
			runStart = -1
			lastGood = -1
			gap = 0
			sumAgree = 0
			goodFrames = 0
			pendingStart = -1
			pendingStreak = 0
			pendingSum = 0
		}

		for i := startA; i < endA; i++ {
			agree := 32 - bits.OnesCount32(fpA[i]^fpB[i+lag])
			if agree >= fpMinBitAgree {
				if runStart < 0 {
					// Require 3 consecutive agreeing frames (~384ms) to open a run, preventing
					// isolated random noise frames from pulling StartA earlier than the real intro.
					if pendingStart < 0 {
						pendingStart = i
						pendingStreak = 1
						pendingSum = agree
					} else {
						pendingStreak++
						pendingSum += agree
					}
					if pendingStreak >= 3 {
						runStart = pendingStart
						lastGood = i
						gap = 0
						sumAgree = pendingSum
						goodFrames = pendingStreak
					}
				} else {
					lastGood = i
					gap = 0
					sumAgree += agree
					goodFrames++
				}
			} else if runStart >= 0 {
				gap++
				sumAgree += agree
				if gap > fpMaxGapFrames {
					flushRun()
				}
			} else {
				pendingStart = -1
				pendingStreak = 0
				pendingSum = 0
			}
		}
		flushRun()
	}

	return best, found
}

// extractEpisodeFingerprint extracts (or loads from disk cache) the audio fingerprint for one episode.
func (s *Service) extractEpisodeFingerprint(ctx context.Context, src *model.MediaSource, minutes int) ([]uint32, error) {
	if src == nil {
		return nil, errors.New("nil media source")
	}
	cachePath := s.fingerprintCachePath(src.ID, minutes)
	if fp, err := readFingerprintCache(cachePath); err == nil && len(fp) > 0 {
		return fp, nil
	}

	if s.ffmpegBin == "" {
		return nil, errors.New("ffmpeg unavailable for audio fingerprint extraction")
	}

	target := src.Path
	ua := ""
	if src.SourceType == "strm" {
		target = strings.TrimSpace(src.StrmURL)
		if target == "" {
			return nil, errors.New("empty strm target")
		}
		lower := strings.ToLower(target)
		if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
			s.mu.RLock()
			resolver := s.strmResolver
			s.mu.RUnlock()
			if resolver != nil {
				if resolvedURL, resolvedUA, err := resolver(ctx, src); err == nil && resolvedURL != "" {
					target = resolvedURL
					ua = resolvedUA
				}
			}
		}
	}

	// Acquire configured fingerprint concurrency semaphore.
	s.mu.RLock()
	sem := s.fpSem
	s.mu.RUnlock()
	select {
	case sem <- struct{}{}:
		defer func() { <-sem }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	runCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()

	secs := minutes * 60
	args := []string{"-v", "error"}
	lower := strings.ToLower(target)
	if ua != "" && (strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://")) {
		args = append(args, "-user_agent", ua)
	}
	args = append(args,
		"-t", fmt.Sprintf("%d", secs),
		"-i", target,
		"-vn",
		"-ac", "1",
		"-ar", fmt.Sprintf("%d", fpSampleRate),
		"-f", "s16le",
		"pipe:1",
	)

	cmd := exec.CommandContext(runCtx, s.ffmpegBin, args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}

	maxBytes := int64(secs) * int64(fpSampleRate) * 2
	rawPCM, readErr := io.ReadAll(io.LimitReader(stdout, maxBytes+4096))
	waitErr := cmd.Wait()
	if readErr != nil {
		return nil, readErr
	}
	if waitErr != nil && len(rawPCM) < fpWindowSize*4 {
		return nil, fmt.Errorf("ffmpeg audio extraction failed: %w", waitErr)
	}

	samples := bytesToInt16LE(rawPCM)
	fp := ExtractFingerprintFromPCM(samples)
	if len(fp) == 0 {
		return nil, errors.New("insufficient audio samples for fingerprinting")
	}
	_ = writeFingerprintCache(cachePath, fp)
	return fp, nil
}

func bytesToInt16LE(raw []byte) []int16 {
	n := len(raw) / 2
	samples := make([]int16, n)
	for i := 0; i < n; i++ {
		samples[i] = int16(binary.LittleEndian.Uint16(raw[i*2 : i*2+2]))
	}
	return samples
}

func (s *Service) fingerprintCachePath(sourceID string, minutes int) string {
	dir := filepath.Join(strings.TrimSpace(s.dataDir), "fingerprints")
	if strings.TrimSpace(s.dataDir) == "" {
		dir = filepath.Join(".", "data", "fingerprints")
	}
	return filepath.Join(dir, fmt.Sprintf("%s_%dm.fp", sourceID, minutes))
}

func writeFingerprintCache(path string, fp []uint32) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	buf := make([]byte, 8+len(fp)*4)
	copy(buf[0:4], fpCacheMagic)
	binary.LittleEndian.PutUint32(buf[4:8], uint32(len(fp)))
	for i, v := range fp {
		binary.LittleEndian.PutUint32(buf[8+i*4:12+i*4], v)
	}
	return os.WriteFile(path, buf, 0o644)
}

func readFingerprintCache(path string) ([]uint32, error) {
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) < 8 || string(raw[0:4]) != fpCacheMagic {
		return nil, os.ErrNotExist
	}
	n := int(binary.LittleEndian.Uint32(raw[4:8]))
	if n <= 0 || len(raw) < 8+n*4 {
		return nil, errors.New("corrupt fingerprint cache")
	}
	out := make([]uint32, n)
	for i := 0; i < n; i++ {
		out[i] = binary.LittleEndian.Uint32(raw[8+i*4 : 12+i*4])
	}
	return out, nil
}
