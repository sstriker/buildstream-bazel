#include <brotli/decode.h>
#include <brotli/encode.h>
#include <bzlib.h>
#include <png.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <zlib.h>

#include <ft2build.h>
#include FT_FREETYPE_H
#include FT_BZIP2_H
#include FT_GZIP_H
#include FT_MODULE_H
#include FT_SYSTEM_H

#define CHECK(condition)                                                     \
  do {                                                                       \
    if (!(condition)) {                                                      \
      fprintf(stderr, "%s:%d: not true: %s\n", __FILE__, __LINE__,           \
              #condition);                                                   \
      exit(1);                                                               \
    }                                                                        \
  } while (0)

/* The letter A, of 5 by 7 pixels. */
static const char kFont[] =
    "STARTFONT 2.1\n"
    "FONT -test-smoke-medium-r-normal--8-80-75-75-c-60-iso10646-1\n"
    "SIZE 8 75 75\n"
    "FONTBOUNDINGBOX 5 7 0 0\n"
    "STARTPROPERTIES 2\nFONT_ASCENT 7\nFONT_DESCENT 0\nENDPROPERTIES\n"
    "CHARS 1\n"
    "STARTCHAR A\nENCODING 65\nSWIDTH 750 0\nDWIDTH 6 0\nBBX 5 7 0 0\n"
    "BITMAP\n20\n50\n88\n88\nF8\n88\n88\nENDCHAR\n"
    "ENDFONT\n";
static const unsigned char kLetter[] = {0x20, 0x50, 0x88, 0x88,
                                        0xF8, 0x88, 0x88};

/* Streams that decompress another one need a memory manager. */
static void *allocate(FT_Memory memory, long size) { return malloc(size); }
static void release(FT_Memory memory, void *block) { free(block); }
static void *resize(FT_Memory memory, long old_size, long size, void *block) {
  return realloc(block, size);
}
static struct FT_MemoryRec_ memory = {NULL, allocate, release, resize};

typedef FT_Error (*Opener)(FT_Stream, FT_Stream);

/* Has FreeType decompress a font by means of another library. */
static void check_font(FT_Library library, Opener open, unsigned char *data,
                       size_t size) {
  FT_StreamRec compressed = {0}, stream = {0};
  compressed.base = data;
  compressed.size = size;
  compressed.memory = stream.memory = &memory;
  CHECK(open(&stream, &compressed) == 0);
  FT_Open_Args arguments = {0};
  arguments.flags = FT_OPEN_STREAM;
  arguments.stream = &stream;
  FT_Face face;
  CHECK(FT_Open_Face(library, &arguments, 0, &face) == 0);
  CHECK(FT_Select_Size(face, 0) == 0);
  CHECK(FT_Load_Char(face, 'A', FT_LOAD_RENDER | FT_LOAD_TARGET_MONO) == 0);
  const FT_Bitmap *bitmap = &face->glyph->bitmap;
  CHECK(bitmap->rows == sizeof(kLetter) && bitmap->width == 5);
  for (unsigned int y = 0; y < bitmap->rows; ++y)
    CHECK(bitmap->buffer[(int)y * bitmap->pitch] == kLetter[y]);
  FT_Done_Face(face);
}

int main(void) {
  unsigned char compressed[4096], output[sizeof(kFont)];

  /* zlib-ng, in the format of gzip. */
  z_stream z = {0};
  CHECK(strstr(zlibVersion(), "zlib-ng") != NULL);
  CHECK(strcmp(zlibVersion(), ZLIB_VERSION) == 0);
  CHECK(deflateInit2(&z, 9, Z_DEFLATED, 15 + 16, 8, Z_DEFAULT_STRATEGY) == Z_OK);
  z.next_in = (unsigned char *)kFont;
  z.avail_in = sizeof(kFont) - 1;
  z.next_out = compressed;
  z.avail_out = sizeof(compressed);
  CHECK(deflate(&z, Z_FINISH) == Z_STREAM_END);
  CHECK(deflateEnd(&z) == Z_OK);

  FT_Library library;
  CHECK(FT_New_Library(&memory, &library) == 0);
  FT_Add_Default_Modules(library);
  check_font(library, FT_Stream_OpenGzip, compressed, z.total_out);

  unsigned int length = sizeof(compressed);
  CHECK(BZ2_bzBuffToBuffCompress((char *)compressed, &length, (char *)kFont,
                                 sizeof(kFont) - 1, 9, 0, 0) == BZ_OK);
  check_font(library, FT_Stream_OpenBzip2, compressed, length);

  size_t size = sizeof(compressed), output_size = sizeof(output);
  CHECK(BrotliEncoderCompress(11, 22, BROTLI_MODE_TEXT, sizeof(kFont),
                              (const uint8_t *)kFont, &size, compressed));
  CHECK(BrotliDecoderDecompress(size, compressed, &output_size, output) ==
        BROTLI_DECODER_RESULT_SUCCESS);
  CHECK(output_size == sizeof(kFont) && memcmp(output, kFont, sizeof(kFont)) == 0);

  /* libpng, which uses zlib-ng. */
  unsigned char pixels[16 * 16 * 4], read[sizeof(pixels)];
  for (size_t i = 0; i < sizeof(pixels); ++i)
    pixels[i] = i % 4 == 3 ? 255 : (unsigned char)(i * 7);
  png_image image = {0};
  image.version = PNG_IMAGE_VERSION;
  image.width = image.height = 16;
  image.format = PNG_FORMAT_RGBA;
  png_alloc_size_t png_size = sizeof(compressed);
  CHECK(png_image_write_to_memory(&image, compressed, &png_size, 0, pixels, 0,
                                  NULL));
  memset(&image, 0, sizeof(image));
  image.version = PNG_IMAGE_VERSION;
  CHECK(png_image_begin_read_from_memory(&image, compressed, png_size));
  image.format = PNG_FORMAT_RGBA;
  CHECK(png_image_finish_read(&image, NULL, read, 0, NULL));
  CHECK(memcmp(pixels, read, sizeof(pixels)) == 0);

  FT_Int major, minor, patch;
  FT_Library_Version(library, &major, &minor, &patch);
  CHECK(FT_Done_Library(library) == 0);
  printf("zlib %s\nbzip2 %s\nbrotli %x\nlibpng %s\nfreetype %d.%d.%d\n",
         zlibVersion(), BZ2_bzlibVersion(), (unsigned int)BrotliDecoderVersion(),
         png_get_libpng_ver(NULL), major, minor, patch);
  return 0;
}
