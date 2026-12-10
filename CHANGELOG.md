# Changelog

### v0.0.0

- local Typescript script
- youtube -> spotify
- tracking progress in json files

### v1.0.0

- Typescript Lambda
- tracking progress in google sheets(?)

### v2.0.0

- Golang Lambda
- add applemusic -> spotify
- tracking progress in google sheets

### v2.1.0

- gemini to parse youtube descriptions

### v3.0.0

- youtube -> youtube music
- gemini to evaluate success of youtube search api results

### v3.0.1

- update gemini confidence prompt
- add AppVersion to google sheets

### v3.0.2

- stop appending blank rows to google sheets
- fail the run when a google sheets write fails
- skip unfound tracks when adding to playlists
- cap gemini 429 retries at 3 attempts
- require title, artist and url in gemini track schema and skip blank tracks
- batch youtube video lookups, up to 50 ids per request
