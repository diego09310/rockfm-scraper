package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"gopkg.in/vansante/go-ffprobe.v2"
)

// The stream is served through AWS MediaTailor (server-side ad insertion).
// playlist.m3u8 redirects to a master playlist whose only variant points to a
// per-session media playlist (.../<session-uuid>/0.m3u8). That media playlist
// lists the AAC segments, whose ID3 "title" tag holds "ARTIST - TITLE".
// Ad segments (e.g. the pre-roll at the start of every new session) have no title.
const masterPlaylistUrl = "https://rockfm-cope.flumotion.com/playlist.m3u8"

var httpClient = &http.Client{Timeout: 10 * time.Second}

// mediaPlaylistUrl caches the session's media playlist so we don't start a
// new session (and get a new pre-roll ad) on every poll.
var mediaPlaylistUrl *url.URL

// fetchPlaylist downloads an m3u8 file and returns its URIs (non-comment
// lines) resolved against the final URL, after redirects.
func fetchPlaylist(playlistUrl string) ([]*url.URL, error) {
	resp, err := httpClient.Get(playlistUrl)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		io.Copy(io.Discard, resp.Body)
		return nil, fmt.Errorf("GET %s: %s", playlistUrl, resp.Status)
	}
	base := resp.Request.URL
	var uris []*url.URL
	scanner := bufio.NewScanner(resp.Body)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || line[0] == '#' {
			continue
		}
		ref, err := url.Parse(line)
		if err != nil {
			return nil, err
		}
		uris = append(uris, base.ResolveReference(ref))
	}
	return uris, scanner.Err()
}

func newSession() (*url.URL, error) {
	variants, err := fetchPlaylist(masterPlaylistUrl)
	if err != nil {
		return nil, err
	}
	if len(variants) == 0 {
		return nil, fmt.Errorf("no variants in master playlist")
	}
	return variants[0], nil
}

func getSegments() ([]*url.URL, error) {
	if mediaPlaylistUrl != nil {
		segments, err := fetchPlaylist(mediaPlaylistUrl.String())
		if err == nil && len(segments) > 0 {
			return segments, nil
		}
		log.Println("Session expired, starting a new one:", err)
	}
	session, err := newSession()
	if err != nil {
		return nil, err
	}
	mediaPlaylistUrl = session
	return fetchPlaylist(session.String())
}

func getCurrentSong() Song {
	segments, err := getSegments()
	if err != nil {
		log.Println("Error getting playlist:", err)
		mediaPlaylistUrl = nil
		return Song{}
	}
	if len(segments) == 0 {
		log.Println("Empty media playlist")
		return Song{}
	}
	ctx, cancelFn := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelFn()
	data, err := ffprobe.ProbeURL(ctx, segments[len(segments)-1].String())
	if err != nil {
		log.Println("Error probing URL:", err)
		return Song{}
	}
	title, err := data.Format.TagList.GetString("title")
	if err != nil {
		// No title: an ad is playing.
		return Song{}
	}
	song := strings.SplitN(strings.TrimSuffix(title, " <nil>"), " - ", 2)
	if len(song) != 2 {
		return Song{}
	}
	return Song{Artist: strings.TrimSpace(song[0]), Title: strings.TrimSpace(song[1])}
}
