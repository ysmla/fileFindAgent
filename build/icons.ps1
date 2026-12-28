# Regenerate the Windows folder and search glyph from its vector geometry.
$ErrorActionPreference = 'Stop'
Add-Type -AssemblyName System.Drawing
function New-ClientIcon([int]$size, [bool]$warning) {
    $image = [Drawing.Bitmap]::new($size, $size)
    $graphics = [Drawing.Graphics]::FromImage($image)
    $graphics.SmoothingMode = [Drawing.Drawing2D.SmoothingMode]::AntiAlias
    $graphics.ScaleTransform($size / 64, $size / 64)
    $rear = [Drawing.Drawing2D.GraphicsPath]::new()
    $rear.AddArc(2, 8, 16, 16, 180, 90)
    $rear.AddLine(10, 8, 22, 8)
    $rear.AddBezier(22, 8, 27, 8, 28, 15, 33, 15)
    $rear.AddArc(46, 15, 16, 16, 270, 90)
    $rear.AddLine(62, 23, 62, 40)
    $rear.AddLine(62, 40, 2, 40)
    $rear.CloseFigure()
    $front = [Drawing.Drawing2D.GraphicsPath]::new()
    $front.AddArc(2, 21, 14, 14, 180, 90)
    $front.AddArc(48, 21, 14, 14, 270, 90)
    $front.AddArc(48, 43, 14, 14, 0, 90)
    $front.AddArc(2, 43, 14, 14, 90, 90)
    $front.CloseFigure()
    $light = [Drawing.SolidBrush]::new([Drawing.ColorTranslator]::FromHtml('#4ac9aa'))
    $dark = [Drawing.SolidBrush]::new([Drawing.ColorTranslator]::FromHtml('#007c77'))
    $pen = [Drawing.Pen]::new([Drawing.Color]::White, 4.8)
    $pen.EndCap = [Drawing.Drawing2D.LineCap]::Round
    $graphics.FillPath($light, $rear)
    $graphics.FillPath($dark, $front)
    $graphics.DrawEllipse($pen, 27, 28, 17, 17)
    $graphics.DrawLine($pen, 42, 43, 50, 51)
    if ($warning) {
        $graphics.FillEllipse([Drawing.Brushes]::White, 38, 1, 26, 26)
        $graphics.FillEllipse([Drawing.Brushes]::OrangeRed, 41, 4, 20, 20)
    }
    $stream = [IO.MemoryStream]::new()
    $image.Save($stream, [Drawing.Imaging.ImageFormat]::Png)
    $bytes = $stream.ToArray()
    foreach ($obj in @($stream, $light, $dark, $pen, $front, $rear, $graphics, $image)) { $obj.Dispose() }
    return ,$bytes
}
$cmd = Join-Path $PSScriptRoot '../cmd/filefindagent'
[IO.File]::WriteAllBytes((Join-Path $cmd 'icon.png'), (New-ClientIcon 256 $false))
[IO.File]::WriteAllBytes((Join-Path $cmd 'warning.png'), (New-ClientIcon 64 $true))
$sizes = @(16, 24, 32, 48, 64, 128, 256)
$writer = [IO.BinaryWriter]::new([IO.File]::Create((Join-Path $PSScriptRoot 'app.ico')))
try {
    $writer.Write([uint16]0)
    $writer.Write([uint16]1)
    $writer.Write([uint16]$sizes.Count)
    $offset = 6 + 16 * $sizes.Count
    $entries = [Collections.Generic.List[byte[]]]::new()
    foreach ($size in $sizes) {
        $bytes = New-ClientIcon $size $false
        $entries.Add($bytes)
        $writer.Write([byte]($size % 256))
        $writer.Write([byte]($size % 256))
        $writer.Write([uint16]0)
        $writer.Write([uint16]1)
        $writer.Write([uint16]32)
        $writer.Write([uint32]$bytes.Length)
        $writer.Write([uint32]$offset)
        $offset += $bytes.Length
    }
    foreach ($bytes in $entries) { $writer.Write($bytes) }
} finally { $writer.Dispose() }
