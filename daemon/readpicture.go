package main

import (
	"context"
	"fmt"
	"os"

	"mochiii/daemon/mcp"
)

// READ_FILE ON A PICTURE GIVES THE PICTURE (2026-12-22).
//
// THE DEFECT, seen on Windows: asked about a screenshot by its path, the agent
// called read_file, got the PNG's bytes as text, and answered that it could not
// see what was in it -- with OCR built in, and a model that can see.
//
// NOW read_file on a picture returns it as a tool's picture (toolimages.go): a
// model that can see is shown it; one that cannot gets the text in it, read on
// this machine by OCR (ocr.go, blindPictures). Only when OCR cannot run is a
// tool's picture left out for such a model, and its result says so.

// readFilePicture is read_file's answer for a file that starts like a picture.
func readFilePicture(full, shown string, size int64) (mcp.Result, error) {
	if size > mcp.MaxImageBytes {
		return toolError("%s is a picture of %.1f MB; read_file shows pictures up to %d MB", shown, float64(size)/(1<<20), mcp.MaxImageBytes>>20)
	}
	data, _, err := readBoundedFile(full, mcp.MaxImageBytes)
	if err != nil {
		return toolError("cannot read %s", shown)
	}
	part, refused := prepareImage(data)
	if refused != "" {
		// Named as main's readtext.go names any binary file, with why it is not a picture.
		return toolError("%s is a binary file, not text: read_file cannot show it. It starts like a picture, "+
			"but %s", shown, refused)
	}
	format := imageFormat(data)
	return mcp.Result{
		Content: fmt.Sprintf("%s is a picture (%s, %d×%d, %d KB), not text: it is given to you as a picture "+
			"after these tool results. A model that cannot see pictures is given the text in it instead, "+
			"read on this machine by OCR.", shown, format, part.W, part.H, (size+1023)/1024),
		Images: []mcp.Image{{MIMEType: "image/" + format, Data: data}},
	}, nil
}

// isPictureFile is isImageFile for a file already statted: a regular file
// that starts like a picture.
func isPictureFile(full string, info os.FileInfo) bool {
	return info.Mode().IsRegular() && isImageFile(full)
}

// blindPictures is placed -- a request's messages with the tools' pictures
// placed (placeToolImages) -- for a model that cannot see: every picture as the
// text OCR reads in it. When OCR cannot run, the tools' pictures are left out
// (asked placed blind) and the request goes without them; a question's own
// picture cannot be, and false ends the question (noVisionError).
func blindPictures(ctx context.Context, model string, asked, placed []chatMessage) ([]chatMessage, bool) {
	if read, ok := readTextInstead(ctx, model, placed); ok {
		return read, true
	}
	if without := placeToolImages(asked, true); !hasImages(without) {
		return without, true
	}
	return nil, false
}
