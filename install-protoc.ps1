# PowerShell script to install protoc and Go plugins manually
Write-Host "Installing Protocol Buffers compiler (protoc) and Go plugins..." -ForegroundColor Green

# Create tools directory
$toolsDir = "C:\tools\protoc"
New-Item -ItemType Directory -Force -Path $toolsDir | Out-Null

# Download protoc
$protocVersion = "25.1"
$protocUrl = "https://github.com/protocolbuffers/protobuf/releases/download/v$protocVersion/protoc-$protocVersion-win64.zip"
$protocZip = "$toolsDir\protoc.zip"

Write-Host "Downloading protoc v$protocVersion..."
Invoke-WebRequest -Uri $protocUrl -OutFile $protocZip

Write-Host "Extracting protoc..."
Expand-Archive -Path $protocZip -DestinationPath $toolsDir -Force
Remove-Item $protocZip

# Add to PATH
$protocBin = "$toolsDir\bin"
$currentPath = [Environment]::GetEnvironmentVariable("PATH", "User")
if ($currentPath -notlike "*$protocBin*") {
    Write-Host "Adding protoc to PATH..."
    [Environment]::SetEnvironmentVariable("PATH", "$currentPath;$protocBin", "User")
}

# Refresh current session PATH
$env:PATH += ";$protocBin"

Write-Host "Testing protoc installation..."
& "$protocBin\protoc.exe" --version

# Install Go plugins
Write-Host "Installing Go protobuf plugins..."
go install google.golang.org/protobuf/cmd/protoc-gen-go@latest
go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@latest
go install github.com/grpc-ecosystem/grpc-gateway/v2/protoc-gen-grpc-gateway@latest

Write-Host "Installation complete!" -ForegroundColor Green
Write-Host "Please restart your PowerShell session or run: `$env:PATH += ';$protocBin'" -ForegroundColor Yellow
