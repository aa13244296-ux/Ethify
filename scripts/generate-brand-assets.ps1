$ErrorActionPreference = "Stop"

$RepoRoot = Split-Path -Parent $PSScriptRoot
$AssetDir = Join-Path $RepoRoot "assets"

$source = @'
using System;
using System.Drawing;
using System.Drawing.Drawing2D;
using System.Drawing.Imaging;
using System.IO;

public static class SplixoBrandAssets
{
    private static Color Navy = Color.FromArgb(10, 18, 30);

    public static void Generate(string directory, string logoPath)
    {
        Directory.CreateDirectory(directory);
        File.Copy(logoPath, Path.Combine(directory, "logo.png"), true);
        File.Copy(logoPath, Path.Combine(directory, "logo_clean.png"), true);
        string webAssets = Path.Combine(Path.GetDirectoryName(directory), "web", "assets");
        Directory.CreateDirectory(webAssets);
        File.Copy(logoPath, Path.Combine(webAssets, "logo.png"), true);
        using (Bitmap logo = new Bitmap(logoPath))
        {
            using (Bitmap jpg = new Bitmap(logo.Width, logo.Height, PixelFormat.Format24bppRgb))
            using (Graphics graphics = Graphics.FromImage(jpg))
            {
                graphics.Clear(Navy);
                graphics.DrawImage(logo, 0, 0, logo.Width, logo.Height);
                jpg.Save(Path.Combine(directory, "logo.jpg"), ImageFormat.Jpeg);
            }
            DrawBanner(Path.Combine(directory, "banner.jpg"), logo);
            WriteIcon(Path.Combine(directory, "icon.ico"), logo);
        }
    }

    private static void DrawBanner(string path, Image logo)
    {
        using (Bitmap bitmap = new Bitmap(1600, 500, PixelFormat.Format24bppRgb))
        using (Graphics graphics = Graphics.FromImage(bitmap))
        {
            graphics.SmoothingMode = SmoothingMode.AntiAlias;
            graphics.Clear(Navy);
            using (LinearGradientBrush background = new LinearGradientBrush(
                new Rectangle(0, 0, 1600, 500), Color.FromArgb(17, 34, 51), Navy, 0f))
                graphics.FillRectangle(background, 0, 0, 1600, 500);

            graphics.DrawImage(logo, 86, 50, 400, 400);

            using (Font title = new Font("Segoe UI", 72, FontStyle.Bold, GraphicsUnit.Pixel))
            using (Font subtitle = new Font("Segoe UI", 24, FontStyle.Regular, GraphicsUnit.Pixel))
            using (LinearGradientBrush wordmark = new LinearGradientBrush(
                new Point(560, 165), new Point(1120, 165), Color.White, Color.FromArgb(112, 145, 255)))
            using (SolidBrush subtext = new SolidBrush(Color.FromArgb(172, 190, 204)))
            {
                graphics.DrawString("SPLIXO", title, wordmark, 560, 135);
                graphics.DrawString("MULTI-ADAPTER DOWNLOADS. CLEAR NETWORK CONTROL.", subtitle, subtext, 568, 235);
            }
            bitmap.Save(path, ImageFormat.Jpeg);
        }
    }

    private static void WriteIcon(string path, Image logo)
    {
        int[] sizes = new int[] { 16, 24, 32, 48, 64, 128, 256 };
        byte[][] images = new byte[sizes.Length][];
        for (int i = 0; i < sizes.Length; i++)
        {
            using (Bitmap bitmap = new Bitmap(sizes[i], sizes[i], PixelFormat.Format32bppArgb))
            using (MemoryStream stream = new MemoryStream())
            using (Graphics graphics = Graphics.FromImage(bitmap))
            {
                Prepare(graphics, sizes[i]);
                graphics.Clear(Color.Transparent);
                graphics.DrawImage(logo, 0, 0, sizes[i], sizes[i]);
                bitmap.Save(stream, ImageFormat.Png);
                images[i] = stream.ToArray();
            }
        }

        using (FileStream file = File.Create(path))
        using (BinaryWriter writer = new BinaryWriter(file))
        {
            writer.Write((ushort)0);
            writer.Write((ushort)1);
            writer.Write((ushort)sizes.Length);
            int offset = 6 + 16 * sizes.Length;
            for (int i = 0; i < sizes.Length; i++)
            {
                byte dimension = sizes[i] == 256 ? (byte)0 : (byte)sizes[i];
                writer.Write(dimension);
                writer.Write(dimension);
                writer.Write((byte)0);
                writer.Write((byte)0);
                writer.Write((ushort)1);
                writer.Write((ushort)32);
                writer.Write((uint)images[i].Length);
                writer.Write((uint)offset);
                offset += images[i].Length;
            }
            for (int i = 0; i < images.Length; i++)
                writer.Write(images[i]);
        }
    }

    private static void Prepare(Graphics graphics, int size)
    {
        graphics.SmoothingMode = SmoothingMode.AntiAlias;
        graphics.InterpolationMode = InterpolationMode.HighQualityBicubic;
        graphics.PixelOffsetMode = PixelOffsetMode.HighQuality;
        graphics.CompositingQuality = CompositingQuality.HighQuality;
    }

}
'@

Add-Type -TypeDefinition $source -ReferencedAssemblies System.Drawing
$LogoPath = Join-Path $RepoRoot "ui_source\public\assets\logo.png"
if (-not (Test-Path $LogoPath)) {
    throw "The supplied Splixo logo was not found at $LogoPath"
}
[SplixoBrandAssets]::Generate($AssetDir, $LogoPath)
Write-Host "Generated Splixo artwork and Windows icon from $LogoPath"
