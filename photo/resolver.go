package photo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/hatienl0i2612/tiktok-crawler/media"
	"github.com/hatienl0i2612/tiktok-crawler/tiktok"
	"github.com/hatienl0i2612/tiktok-crawler/video"
)

var photoPathPattern = regexp.MustCompile(`^/@[^/]+/photo/([0-9]+)/?$`)

// Resolve crawls a TikTok Photo Post or photo Story and returns its images in display order.
func (client *Client) Resolve(ctx context.Context, rawURL string) (*Result, error) {
	if client == nil || client.session == nil {
		return nil, errors.New("TikTok Photo Post client is not configured")
	}
	inputURL, err := tiktok.ParseURL(rawURL)
	if err != nil {
		return nil, err
	}
	photoID := photoIDFromURL(inputURL)
	if photoID == "" {
		return nil, errors.New("URL must contain a TikTok /photo/<id> path")
	}
	body, err := tiktok.FetchPlayerItem(ctx, client.session, photoID, inputURL.String(), maxMetadataResponseSize)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return client.resolveFallback(ctx, inputURL, photoID, err)
	}
	var response playerResponse
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	if err := decoder.Decode(&response); err != nil {
		return client.resolveFallback(ctx, inputURL, photoID, fmt.Errorf("decode player metadata: %w", err))
	}
	if response.StatusCode != 0 {
		return client.resolveFallback(ctx, inputURL, photoID, fmt.Errorf("TikTok player returned status %d: %s", response.StatusCode, response.StatusMsg))
	}
	if len(response.Items) == 0 {
		return client.resolveFallback(ctx, inputURL, photoID, nil)
	}
	item := response.Items[0]
	resolvedID := item.IDStr
	if resolvedID == "" {
		resolvedID = item.ID.String()
	}
	if resolvedID != "" && resolvedID != photoID {
		return nil, fmt.Errorf("TikTok player returned Photo Post %s instead of %s", resolvedID, photoID)
	}
	result := &Result{
		InputURL:  inputURL.String(),
		FinalURL:  inputURL.String(),
		Sources:   []string{"player/api/v1/items"},
		FetchedAt: time.Now().UTC(),
		Post: video.Video{
			ID:          resolvedID,
			Description: item.Description,
			Region:      item.Region,
			Author: video.Author{
				SecUID:     item.AuthorInfo.SecretID,
				UniqueID:   item.AuthorInfo.UniqueID,
				Nickname:   item.AuthorInfo.Nickname,
				AvatarURLs: media.UniqueStrings(item.AuthorInfo.AvatarURLs),
			},
			Statistics: video.Statistics{
				LikeCount:    item.StatisticsInfo.DiggCount,
				CommentCount: item.StatisticsInfo.CommentCount,
				ShareCount:   item.StatisticsInfo.ShareCount,
			},
			Music: video.Music{ID: item.MusicInfo.IDStr, Title: item.MusicInfo.Title, Author: item.MusicInfo.Author},
		},
		Images: makeImages(item.ImagePostInfo.Images),
	}
	if embed, embedErr := client.fetchEmbedPhoto(ctx, photoID, inputURL.String()); embedErr == nil {
		mergeEmbedMetadata(&result.Post, embed)
		if len(result.Images) == 0 {
			result.Images = makeEmbedImages(embed.ImagePostInfo.DisplayImages)
		}
		result.Sources = append(result.Sources, "embed/v2")
	} else {
		result.Warnings = append(result.Warnings, "embed metadata unavailable: "+embedErr.Error())
	}
	if len(result.Images) == 0 {
		return client.resolveFallback(ctx, inputURL, photoID, errors.New("TikTok player returned metadata but no downloadable Photo Post images"))
	}
	return result, nil
}

func (client *Client) resolveFallback(ctx context.Context, inputURL *url.URL, photoID string, playerErr error) (*Result, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	result, pageErr := client.fetchPagePhoto(ctx, inputURL, photoID)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if pageErr != nil {
		embed, embedErr := client.fetchEmbedPhoto(ctx, photoID, inputURL.String())
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if embedErr != nil {
			return nil, errors.Join(playerErr, fmt.Errorf("Photo Post page fallback failed: %w", pageErr), fmt.Errorf("Photo Post embed fallback failed: %w", embedErr))
		}
		result = buildEmbedResult(inputURL.String(), embed, playerErr == nil)
		if len(result.Images) == 0 {
			return nil, errors.Join(playerErr, pageErr, errors.New("TikTok returned embed metadata but no downloadable images"))
		}
		result.Warnings = append(result.Warnings, "Photo Post page unavailable: "+pageErr.Error())
	}
	if playerErr != nil {
		result.Warnings = append(result.Warnings, "player metadata unavailable: "+playerErr.Error())
	}
	return result, nil
}

func mergeMusic(target *video.Music, source video.Music) {
	if source.ID != "" {
		target.ID = source.ID
	}
	if source.Title != "" {
		target.Title = source.Title
	}
	if source.Author != "" {
		target.Author = source.Author
	}
	target.PlaybackURLs = media.UniqueStrings(append(target.PlaybackURLs, source.PlaybackURLs...))
	target.CoverURLs = media.UniqueStrings(append(target.CoverURLs, source.CoverURLs...))
}

func photoIDFromURL(parsed *url.URL) string {
	if parsed == nil {
		return ""
	}
	matches := photoPathPattern.FindStringSubmatch(parsed.EscapedPath())
	if len(matches) != 2 {
		return ""
	}
	return matches[1]
}

func makeImages(source []postImage) []Image {
	images := make([]Image, 0, len(source))
	for index, item := range source {
		variants := makeImageVariants(item)
		if len(variants) == 0 {
			continue
		}
		images = append(images, Image{Index: index + 1, Media: variants})
	}
	return images
}

func makeImageVariants(image postImage) []media.Variant {
	variants := appendImageVariant(nil, image.DisplayImage, false, "display")
	variants = appendImageVariant(variants, image.OwnerWatermarkImage, true, "owner_watermark")
	variants = appendImageVariant(variants, image.UserWatermarkImage, true, "user_watermark")
	variants = appendImageVariant(variants, image.WatermarkImage, true, "watermark")
	media.Sort(variants)
	return variants
}

func appendImageVariant(variants []media.Variant, address imageAddress, watermarked bool, kind string) []media.Variant {
	urls := address.URLList
	if watermarked {
		urls = media.WatermarkURLs(urls, variants)
	} else {
		urls = media.UniqueStrings(urls)
	}
	if len(urls) == 0 {
		return variants
	}
	primaryURL := urls[0]
	for _, current := range variants {
		if current.Watermarked == watermarked && current.URL == primaryURL {
			return variants
		}
	}
	return append(variants, media.Variant{
		Type:        "image",
		Kind:        kind,
		Watermarked: watermarked,
		Codec:       "image",
		Format:      imageFormat(primaryURL),
		Quality:     media.QualityName(address.Height),
		Width:       address.Width,
		Height:      address.Height,
		Size:        address.DataSize,
		URI:         address.URI,
		URL:         primaryURL,
		BackupURLs:  urls[1:],
		ExpiresAt:   tiktok.ExpiryFromURL(primaryURL),
	})
}

func imageFormat(rawURL string) string {
	parsed, err := url.Parse(rawURL)
	if err == nil {
		if extension := strings.TrimPrefix(strings.ToLower(path.Ext(parsed.Path)), "."); extension != "" {
			return extension
		}
	}
	return "jpeg"
}
