package main

import (
	"fmt"
	"html"
	"slices"
	"strconv"
	"strings"
	"time"
	"tony-g/internal"
	"tony-g/internal/gemini"
	"tony-g/internal/googlesheets"
	"tony-g/internal/ssm"
	"tony-g/internal/youtube"

	"github.com/aws/aws-lambda-go/lambda"
)

type Evt struct {
	MaxVideosPerRun int      `json:"maxVideosPerRun"`
	VideoIds        []string `json:"videoIds"`
}

// how long does 10vids take?
// 5-6min
const MAX_VIDEOS_PER_RUN = 10

func handleLambdaEvent(evt Evt) {
	now := time.Now()
	timestamp := now.Format(time.RFC3339)

	paramClient := ssm.NewClient()
	paramClient.LoadParameterValues()

	yt := youtube.NewClient(youtube.YtClientConfig{
		ApiKey:       paramClient.YoutubeApiKey.Value,
		ClientId:     paramClient.YoutubeClientId.Value,
		ClientSecret: paramClient.YoutubeClientSecret.Value,
		RefreshToken: paramClient.YoutubeRefreshToken.Value,
	})
	allTonysVideos := yt.LoadAllPlaylistItems(youtube.TonysWeeklyPlaylistId)
	// remove vid which aren't weekly track reviews
	tonysReviewVideos := youtube.GetReviewVideos(allTonysVideos)

	fmt.Printf("Loaded %d tonys review videos\n", len(tonysReviewVideos))
	if len(tonysReviewVideos) == 0 {
		return
	}

	// sort oldest vids to newest so playlist order is nicely nicely
	slices.SortFunc(tonysReviewVideos, func(a, z youtube.PlaylistItem) int {
		if a.Snippet.PublishedAt < z.Snippet.PublishedAt {
			return -1
		}
		if a.Snippet.PublishedAt > z.Snippet.PublishedAt {
			return 1
		}
		return 0
	})

	gs := googlesheets.NewClient(googlesheets.Secrets{
		Email:      paramClient.GoogleClientEmail.Value,
		PrivateKey: paramClient.GooglePrivateKey.Value,
	})

	prevReviewVideos := gs.GetTonysVideos()
	fmt.Printf("Loaded %d scraped youtube videos from google sheets\n", len(prevReviewVideos))

	prevVideoMap := map[string]bool{}
	for _, v := range prevReviewVideos {
		prevVideoMap[v.Id] = true
	}

	nextVideos := []youtube.PlaylistItem{}
	for _, v := range tonysReviewVideos {
		if prevVideoMap[v.Snippet.ResourceId.VideoId] {
			continue
		}
		// can use event.VideoIds to process a specific set of videos
		if len(evt.VideoIds) > 0 {
			if !slices.Contains(evt.VideoIds, v.Snippet.ResourceId.VideoId) {
				continue
			}
		}

		nextVideos = append(nextVideos, v)
	}
	fmt.Printf("%d Review Videos to pull tracks from\n", len(nextVideos))
	if len(nextVideos) == 0 {
		return
	}

	gem := gemini.NewClient(
		paramClient.GeminiApiKey.Value,
	)

	nextTrackRows := []googlesheets.FoundTrackRow{}
	nextVideoRows := []googlesheets.TonyVideoRow{}

	// set max amount of videos to process in one go
	// in case there are a lot - we dont wanna try do too many and fail due to google api quota
	// hard cap set by MAX_VIDEOS_PER_RUN, but can be further limited by evt.MaxVideosPerRun
	upper := min(MAX_VIDEOS_PER_RUN, len(nextVideos))
	if evt.MaxVideosPerRun > 0 {
		upper = min(upper, evt.MaxVideosPerRun)
	}

	nextVideos = nextVideos[0:upper]
	for i, v := range nextVideos {
		fmt.Printf("Getting tracks from description %d/%d\r", i+1, len(nextVideos))
		nextTracks := gem.ParseYoutubeDescription(v.Snippet.Description)

		nv := googlesheets.TonyVideoRow{
			Id:          v.Snippet.ResourceId.VideoId,
			Title:       v.Snippet.Title,
			PublishedAt: v.Snippet.PublishedAt,
			TotalTracks: len(nextTracks),
			AddedAt:     timestamp,
			AppVersion:  internal.APP_VERSION,
		}
		nextVideoRows = append(nextVideoRows, nv)

		videoDate, err := time.Parse(time.RFC3339, v.Snippet.PublishedAt)
		year := -1
		if err == nil {
			year = videoDate.Year()
		}

		for _, t := range nextTracks {
			r := googlesheets.FoundTrackRow{
				Title:                  t.Title,
				Artist:                 t.Artist,
				FoundVideoTitle:        "",
				FoundChannelTitle:      "",
				FoundVideoId:           "",
				Link:                   t.Url,
				ReviewVideoId:          v.Snippet.ResourceId.VideoId,
				ReviewVideoPublishDate: v.Snippet.PublishedAt,
				AddedAt:                timestamp,
				Playlist:               strconv.Itoa(year),
				AppVersion:             internal.APP_VERSION,
			}

			nextTrackRows = append(nextTrackRows, r)
		}
	}
	fmt.Printf("\nGemini found %d tracks in %d video descriptions\n", len(nextTrackRows), len(nextVideos))
	if len(nextTrackRows) == 0 {
		return
	}

	// videos.list costs 1 quota unit per request vs 100 for search
	linkIds := []string{}
	for _, t := range nextTrackRows {
		id := youtube.GetYoutubeVideoID(t.Link)
		if id != "" && !slices.Contains(linkIds, id) {
			linkIds = append(linkIds, id)
		}
	}
	linkedVideos := map[string]youtube.VideoResource{}
	for _, v := range yt.GetVideosById(linkIds) {
		linkedVideos[v.Id] = v
	}
	fmt.Printf("Found %d / %d linked videos\n", len(linkedVideos), len(linkIds))

	totalFound := 0
	for i, t := range nextTrackRows {
		fmt.Printf("finding track %d/%d\r", i+1, len(nextTrackRows))

		// missing when the linked video is private or deleted
		if v, ok := linkedVideos[youtube.GetYoutubeVideoID(t.Link)]; ok {
			nextTrackRows[i].FoundVideoId = v.Id
			nextTrackRows[i].FoundVideoTitle = html.UnescapeString(v.Snippet.Title)
			nextTrackRows[i].FoundChannelTitle = html.UnescapeString(v.Snippet.ChannelTitle)
			totalFound++
			continue
		}

		res := yt.FindTrack(youtube.FindTrackInput{
			Artist: t.Artist,
			Title:  t.Title,
		})

		// tbh it seems youtube always returns a video
		if len(res) > 0 {
			nextTrackRows[i].FoundVideoId = res[0].Id.VideoId
			nextTrackRows[i].FoundVideoTitle = html.UnescapeString(res[0].Snippet.Title)
			nextTrackRows[i].FoundChannelTitle = html.UnescapeString(res[0].Snippet.ChannelTitle)
			totalFound++
		}
	}

	fmt.Printf("\nFound %d / %d tracks\n", totalFound, len(nextTrackRows))

	fmt.Println("Generating confidence scores")
	cis := []gemini.ConfidenceScoreInput{}
	for i, t := range nextTrackRows {
		ci := gemini.ConfidenceScoreInput{
			Index:               i,
			QueryTitle:          t.Title,
			QueryArtist:         t.Artist,
			YoutubeVideoTitle:   t.FoundVideoTitle,
			YoutubeChannelTitle: t.FoundChannelTitle,
		}
		cis = append(cis, ci)
	}
	// it's a bit strange that I generate scores and filter tracks
	// even if that track was found by id rather than by search
	// I mainly built this bit to handle bad search results
	scores := gem.GenerateConfidenceScores(cis)

	fmt.Printf("Generated %d confidence scores\n", len(scores))
	// year -> youtube video id
	// used for final youtube.AddPlaylistItems
	toAddByYear := map[string][]string{}
	for i, score := range scores {
		nextTrackRows[i].Confidence = strconv.Itoa(score)

		// only add songs with decent confidence
		if score >= 20 && nextTrackRows[i].FoundVideoId != "" {
			t := nextTrackRows[i]
			toAddByYear[t.Playlist] = append(toAddByYear[t.Playlist], t.FoundVideoId)
		}
	}

	myPlaylists := yt.LoadAllPlaylists()
	fmt.Printf("Loaded %d playlists\n", len(myPlaylists))
	playlistsByYear := map[string]youtube.Playlist{}
	for _, p := range myPlaylists {
		if strings.HasPrefix(p.Snippet.Title, youtube.PlaylistPrefix) {
			year := strings.TrimPrefix(p.Snippet.Title, youtube.PlaylistPrefix)
			playlistsByYear[year] = p
		}
	}
	fmt.Printf("Found %d Melon playlists\n", len(playlistsByYear))

	for year := range toAddByYear {
		videoIds := toAddByYear[year]

		playlist, ok := playlistsByYear[year]
		fmt.Printf("Youtube playlist for %s exists: %t\n", year, ok)

		newTracks := []string{}
		if !ok {
			fmt.Printf("creating Youtube playlist: %s\n", year)
			playlistName := youtube.PlaylistPrefix + year
			playlist = yt.CreatePlaylist(playlistName, "")
			// addem all
			newTracks = videoIds
		} else {
			currentTracks := yt.LoadAllPlaylistItems(playlist.Id)
			fmt.Printf("loaded %d tracks for playlist: %s\n", len(currentTracks), year)

			// only add not yet added
			currentTrackMap := map[string]bool{}
			for _, t := range currentTracks {
				currentTrackMap[t.Snippet.ResourceId.VideoId] = true
			}
			for _, vid := range videoIds {
				if !currentTrackMap[vid] {
					newTracks = append(newTracks, vid)
				}
			}
		}

		fmt.Printf("adding %d tracks to playlist %s\n", len(newTracks), playlist.Snippet.Title)
		// this method is now adding playlist items 1 at time.
		// google api quota issue probbo
		yt.AddPlaylistItems(playlist.Id, newTracks)
	}

	fmt.Printf("Adding %d track rows to google sheets\n", len(nextTrackRows))
	gs.AddFoundTracks(nextTrackRows)

	fmt.Printf("Adding %d video rows to google sheets\n", len(nextVideoRows))
	gs.AddTonysVideos(nextVideoRows)
}

func main() {
	start := time.Now()
	// AWS
	lambda.Start(handleLambdaEvent)

	// LOCAL
	// err := godotenv.Load(".env")
	// if err != nil {
	// 	panic(err)
	// }
	// handleLambdaEvent(Evt{
	// 	// VideoIds: []string{},
	// 	// MaxVideosPerRun: 3,
	// })

	elapsed := time.Since(start)
	fmt.Printf("Execution took %s\n", elapsed)
}
