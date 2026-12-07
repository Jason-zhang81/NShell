@echo off
REM 下载免安装 Go 工具链到 tools\go（不写系统 PATH，不写注册表）
setlocal
cd /d "%~dp0"

if exist tools\go\bin\go.exe (
  echo Go 工具链已存在，跳过下载。
  tools\go\bin\go.exe version
  exit /b 0
)

if not exist tools mkdir tools
echo 正在下载 Go 1.23.10（约 82MB）...
curl -L --retry 3 -o tools\go.zip "https://mirrors.aliyun.com/golang/go1.23.10.windows-amd64.zip"
if errorlevel 1 (
  echo 下载失败，请检查网络或手动下载后解压到 tools\go
  exit /b 1
)

echo 解压中...
powershell -NoProfile -Command "Expand-Archive -Path 'tools\go.zip' -DestinationPath 'tools' -Force"
del tools\go.zip

tools\go\bin\go.exe version
echo 完成。
endlocal
