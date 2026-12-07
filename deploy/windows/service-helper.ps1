param(
    [Parameter(Mandatory = $true)]
    [ValidateSet('hub', 'proxy')]
    [string]$Component,

    [Parameter(Mandatory = $true)]
    [ValidateSet('install', 'uninstall', 'stop', 'firewall-add', 'firewall-remove')]
    [string]$Action,

    [string]$ExePath = "",
    [string]$Listen = "",
    [string]$DataDir = "",
    [string]$PublicUrl = "",
    [string]$ReleaseRepo = "",
    [string]$LogLevel = "info",
    [string]$HubUrl = "",
    [string]$Token = "",
    [string]$ProxyId = "",
    [string]$ProxyName = ""
)

$ErrorActionPreference = 'Stop'

if ($Component -eq 'hub') {
    $svcName = 'PierWardHub'
    $ruleName = 'PierWard Hub'
    $defaultPort = 8090
    if ([string]::IsNullOrWhiteSpace($Listen)) { $Listen = ':8090' }
} else {
    $svcName = 'PierWardProxy'
    $ruleName = 'PierWard Proxy-Agent'
    $defaultPort = 8443
    if ([string]::IsNullOrWhiteSpace($Listen)) { $Listen = ':8443' }
}

function Stop-PierWardService {
    $svc = Get-Service -Name $svcName -ErrorAction SilentlyContinue
    if ($null -eq $svc) {
        return
    }
    if ($svc.Status -ne 'Stopped') {
        Stop-Service -Name $svcName -Force -ErrorAction SilentlyContinue
        $deadline = (Get-Date).AddSeconds(20)
        while ((Get-Date) -lt $deadline) {
            $svc.Refresh()
            if ($svc.Status -eq 'Stopped') {
                break
            }
            Start-Sleep -Milliseconds 500
        }
    }
}

function Remove-PierWardService {
    Stop-PierWardService
    $svc = Get-Service -Name $svcName -ErrorAction SilentlyContinue
    if ($null -eq $svc) {
        return
    }

    if (-not [string]::IsNullOrWhiteSpace($ExePath) -and (Test-Path -LiteralPath $ExePath)) {
        try {
            & $ExePath service uninstall | Out-Null
        } catch {
            # Ignore and fall back to sc.exe delete below if still present
        }
    }

    $svc = Get-Service -Name $svcName -ErrorAction SilentlyContinue
    if ($null -ne $svc) {
        & sc.exe delete $svcName | Out-Null
    }

    $deadline = (Get-Date).AddSeconds(10)
    while ((Get-Date) -lt $deadline) {
        $check = Get-Service -Name $svcName -ErrorAction SilentlyContinue
        if ($null -eq $check) {
            break
        }
        Start-Sleep -Milliseconds 500
    }
}

function Parse-ListenPort([string]$listenAddr, [int]$fallbackPort) {
    if ([string]::IsNullOrWhiteSpace($listenAddr)) {
        return $fallbackPort
    }
    if ($listenAddr.Trim() -match ':(\d+)$') {
        $parsed = [int]$Matches[1]
        if ($parsed -ge 1 -and $parsed -le 65535) {
            return $parsed
        }
    }
    return $fallbackPort
}

function Add-FirewallRule {
    if ([string]::IsNullOrWhiteSpace($ExePath)) {
        throw "ExePath is required for firewall-add"
    }
    $port = Parse-ListenPort $Listen $defaultPort
    Remove-NetFirewallRule -DisplayName $ruleName -ErrorAction SilentlyContinue
    New-NetFirewallRule `
        -DisplayName $ruleName `
        -Direction Inbound `
        -Action Allow `
        -Protocol TCP `
        -LocalPort $port `
        -Program $ExePath `
        -ErrorAction Stop | Out-Null
}

function Remove-FirewallRule {
    Remove-NetFirewallRule -DisplayName $ruleName -ErrorAction SilentlyContinue
}

switch ($Action) {
    'stop' {
        Stop-PierWardService
    }
    'firewall-add' {
        Add-FirewallRule
    }
    'firewall-remove' {
        Remove-FirewallRule
    }
    'uninstall' {
        Remove-PierWardService
        Remove-FirewallRule
        # Intentionally preserve %ProgramData%\PierWard data, DB, and logs
    }
    'install' {
        if ([string]::IsNullOrWhiteSpace($ExePath) -or -not (Test-Path -LiteralPath $ExePath)) {
            throw "Executable not found at '$ExePath'"
        }
        if (-not [string]::IsNullOrWhiteSpace($DataDir)) {
            New-Item -ItemType Directory -Force -Path $DataDir | Out-Null
        }

        Stop-PierWardService
        $existingSvc = Get-Service -Name $svcName -ErrorAction SilentlyContinue

        if ($Component -eq 'hub') {
            if ($null -ne $existingSvc) {
                Remove-PierWardService
            }
            $svcArgs = @('service', 'install', '--listen', $Listen)
            if (-not [string]::IsNullOrWhiteSpace($DataDir)) {
                $svcArgs += @('--data-dir', $DataDir)
            }
            if (-not [string]::IsNullOrWhiteSpace($LogLevel)) {
                $svcArgs += @('--log-level', $LogLevel)
            }
            if (-not [string]::IsNullOrWhiteSpace($PublicUrl)) {
                $svcArgs += @('--public-url', $PublicUrl)
            }
            if (-not [string]::IsNullOrWhiteSpace($ReleaseRepo)) {
                $svcArgs += @('--release-repo', $ReleaseRepo)
            }

            & $ExePath @svcArgs
            if ($LASTEXITCODE -ne 0) {
                throw "Failed to install service $svcName (exit code $LASTEXITCODE)"
            }
            Start-Service -Name $svcName
        } else {
            if ($null -ne $existingSvc -and [string]::IsNullOrWhiteSpace($Token)) {
                # Preserve existing service registration and credentials on upgrade
                Start-Service -Name $svcName
            } elseif ([string]::IsNullOrWhiteSpace($HubUrl) -or [string]::IsNullOrWhiteSpace($Token)) {
                Write-Output "Skipping $svcName service registration: Hub URL and Token are required. Configure and run '$ExePath service install ...' manually."
            } else {
                if ($null -ne $existingSvc) {
                    Remove-PierWardService
                }
                $svcArgs = @(
                    'service', 'install',
                    '--hub-url', $HubUrl,
                    '--token', $Token,
                    '--listen', $Listen
                )
                if (-not [string]::IsNullOrWhiteSpace($DataDir)) {
                    $svcArgs += @('--data-dir', $DataDir)
                }
                if (-not [string]::IsNullOrWhiteSpace($ProxyId)) {
                    $svcArgs += @('--proxy-id', $ProxyId)
                }
                if (-not [string]::IsNullOrWhiteSpace($ProxyName)) {
                    $svcArgs += @('--proxy-name', $ProxyName)
                }

                & $ExePath @svcArgs
                if ($LASTEXITCODE -ne 0) {
                    throw "Failed to install service $svcName (exit code $LASTEXITCODE)"
                }
                Start-Service -Name $svcName
            }
        }
    }
}
