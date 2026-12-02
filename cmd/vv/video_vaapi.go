//go:build vaapi && linux

package main

import "github.com/gen2brain/hwdec/vaapi"

func init() { newSliceDecoder = vaapi.New }
