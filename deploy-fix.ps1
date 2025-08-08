# PowerShell script to build and deploy the updated containerd REST proxy
Write-Host "Building updated containerd REST proxy with enhanced error handling..." -ForegroundColor Green

# Build the Docker image
Write-Host "Building Docker image..."
docker build -t containerd-rest-proxy .

if ($LASTEXITCODE -ne 0) {
    Write-Host "Docker build failed!" -ForegroundColor Red
    exit 1
}

Write-Host "Docker image built successfully!" -ForegroundColor Green
Write-Host ""
Write-Host "To deploy on your Ubuntu server:" -ForegroundColor Yellow
Write-Host "1. Save the image: docker save containerd-rest-proxy > containerd-rest-proxy.tar"
Write-Host "2. Transfer to Ubuntu server: scp containerd-rest-proxy.tar user@server:/tmp/"
Write-Host "3. Load on server: docker load < /tmp/containerd-rest-proxy.tar"
Write-Host "4. Run on server: docker run -v /run/containerd:/run/containerd -p 8080:8080 containerd-rest-proxy"
Write-Host ""
Write-Host "Or if you have direct access to the server:"
Write-Host "docker run -v /run/containerd:/run/containerd -p 8080:8080 containerd-rest-proxy"
