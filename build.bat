@echo off
REM ============================================================
REM  NShell 构建脚本
REM  产出：dist\NShell.exe（单文件，绿色免安装，内嵌图标）
REM ============================================================
setlocal
cd /d "%~dp0"

set GO=%CD%\tools\go\bin\go.exe
if not exist "%GO%" (
  echo [错误] 未找到 Go 工具链：%GO%
  echo 请先运行 setup-go.bat 下载免安装 Go。
  exit /b 1
)

set GOFLAGS=-mod=mod -p=1
set CGO_ENABLED=0
set GOTOOLCHAIN=local

if not exist dist mkdir dist
if not exist assets mkdir assets

REM ---- 1. 图标：不存在则生成 ----
if not exist assets\app.ico (
  echo [1/4] 生成图标...
  "%GO%" run .\.icon\ %CD%
  if errorlevel 1 (
    echo [错误] 图标生成失败
    exit /b 1
  )
) else (
  echo [1/4] 图标已存在，跳过
)

REM ---- 2. 资源对象：把图标写入 exe ----
echo [2/4] 生成资源对象...
if not exist tools\rsrc.exe (
  "%GO%" build -o tools\rsrc.exe github.com/akavel/rsrc
  if errorlevel 1 (
    echo [错误] rsrc 构建失败（需要联网下载依赖）
    exit /b 1
  )
)
tools\rsrc.exe -arch amd64 -ico assets\app.ico -o rsrc_windows_amd64.syso
if errorlevel 1 (
  echo [错误] 生成 .syso 失败
  exit /b 1
)

REM ---- 3. 编译 ----
echo [3/4] 编译中（约需 1-2 分钟）...
"%GO%" build -ldflags "-H=windowsgui -s -w" -o dist\NShell.exe .
if errorlevel 1 (
  echo [错误] 编译失败
  exit /b 1
)

echo [4/4] 完成
REM 附带使用说明，方便分发时一起拷走
if exist README.md copy /Y README.md dist\使用说明.md >nul
for %%F in (dist\NShell.exe) do echo   产物: %%~fF  (%%~zF 字节)
echo.
echo 使用方式：把 NShell.exe 复制到任意目录运行，程序会在同目录创建 data 文件夹。
echo 使用说明：dist\使用说明.md
endlocal
