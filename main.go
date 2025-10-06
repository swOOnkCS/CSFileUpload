package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Config represents the configuration file structure
type Config struct {
	APIKey    string `json:"api_key"`
	GameID    int    `json:"game_id"`
	ModID     int    `json:"mod_id"`
	ChunkSize int64  `json:"chunk_size_mb"` // in MB
}

// CreateSessionResponse from mod.io API
type CreateSessionResponse struct {
	UploadID string `json:"upload_id"`
}

// Logger wrapper for structured logging
type Logger struct {
	file *os.File
}

func NewLogger(filename string) (*Logger, error) {
	f, err := os.OpenFile(filename, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return nil, err
	}
	return &Logger{file: f}, nil
}

func (l *Logger) Log(format string, v ...interface{}) {
	timestamp := time.Now().Format("2006-01-02 15:04:05")
	message := fmt.Sprintf(format, v...)
	logLine := fmt.Sprintf("[%s] %s\n", timestamp, message)
	fmt.Print(logLine)
	l.file.WriteString(logLine)
}

func (l *Logger) Close() {
	l.file.Close()
}

func main() {
	// Parse command-line arguments
	configPath := flag.String("config", "config.json", "Path to config file")
	inputFile := flag.String("file", "", "Path to input zip file (required)")
	flag.Parse()

	if *inputFile == "" {
		log.Fatal("Error: -file parameter is required")
	}

	// Initialize logger
	logger, err := NewLogger("upload_log.txt")
	if err != nil {
		log.Fatalf("Failed to create log file: %v", err)
	}
	defer logger.Close()

	logger.Log("=== Starting Multi-Part Upload Process ===")

	// Load configuration
	config, err := loadConfig(*configPath)
	if err != nil {
		logger.Log("ERROR: Failed to load config: %v", err)
		log.Fatalf("Failed to load config: %v", err)
	}
	logger.Log("SUCCESS: Config loaded (chunk size: %d MB)", config.ChunkSize)

	// Check if input file exists
	if _, err := os.Stat(*inputFile); os.IsNotExist(err) {
		logger.Log("ERROR: Input file does not exist: %s", *inputFile)
		log.Fatalf("Input file does not exist: %s", *inputFile)
	}
	logger.Log("SUCCESS: Input file exists: %s", *inputFile)

	// Generate the three filenames
	filenames := generateFilenames(*inputFile)
	logger.Log("Generated filenames: %v", filenames)

	// Process each file
	for _, filename := range filenames {
		logger.Log("\n--- Processing file: %s ---", filename)

		if err := processFile(filename, config, logger); err != nil {
			logger.Log("ERROR: Failed to process %s: %v", filename, err)
			continue
		}

		logger.Log("SUCCESS: Completed upload for %s", filename)
	}

	logger.Log("\n=== Upload Process Complete ===")
}

func loadConfig(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}

	var config Config
	if err := json.Unmarshal(data, &config); err != nil {
		return nil, err
	}

	return &config, nil
}

func generateFilenames(inputFile string) []string {
	// Extract directory and filename
	dir := filepath.Dir(inputFile)
	filename := filepath.Base(inputFile)

	// Remove extension and platform suffix
	nameWithoutExt := strings.TrimSuffix(filename, filepath.Ext(filename))

	// Find the base name by removing platform suffixes
	baseName := nameWithoutExt
	for _, suffix := range []string{"_server", "_pc", "_android"} {
		if strings.HasSuffix(nameWithoutExt, suffix) {
			baseName = strings.TrimSuffix(nameWithoutExt, suffix)
			break
		}
	}

	// Generate all three filenames
	platforms := []string{"_server", "_pc", "_android"}
	filenames := make([]string, 0, 3)

	for _, platform := range platforms {
		fullName := filepath.Join(dir, baseName+platform+".zip")
		filenames = append(filenames, fullName)
	}

	return filenames
}

func processFile(filename string, config *Config, logger *Logger) error {
	// Check if file exists
	fileInfo, err := os.Stat(filename)
	if os.IsNotExist(err) {
		logger.Log("SKIP: File does not exist: %s", filename)
		return nil // Skip non-existent files
	}
	if err != nil {
		return fmt.Errorf("error checking file: %w", err)
	}

	logger.Log("File size: %.2f MB", float64(fileInfo.Size())/(1024*1024))

	// Open file for reading
	file, err := os.Open(filename)
	if err != nil {
		return fmt.Errorf("failed to open file: %w", err)
	}
	defer file.Close()
	logger.Log("SUCCESS: File opened for reading")

	// Step 1: Create multipart upload session
	uploadID, err := createUploadSession(config, filepath.Base(filename), fileInfo.Size(), logger)
	if err != nil {
		return fmt.Errorf("failed to create upload session: %w", err)
	}
	logger.Log("SUCCESS: Upload session created (ID: %s)", uploadID)

	// Step 2: Upload parts
	chunkSizeBytes := config.ChunkSize * 1024 * 1024
	partNumber := 1
	buffer := make([]byte, chunkSizeBytes)

	for {
		n, err := file.Read(buffer)
		if err != nil && err != io.EOF {
			return fmt.Errorf("failed to read file chunk: %w", err)
		}
		if n == 0 {
			break
		}

		logger.Log("Uploading part %d (%d bytes)...", partNumber, n)
		if err := uploadPart(config, uploadID, buffer[:n], partNumber, logger); err != nil {
			return fmt.Errorf("failed to upload part %d: %w", partNumber, err)
		}
		logger.Log("SUCCESS: Part %d uploaded", partNumber)

		partNumber++

		if err == io.EOF {
			break
		}
	}

	// Step 3: Complete upload session
	if err := completeUpload(config, uploadID, logger); err != nil {
		return fmt.Errorf("failed to complete upload: %w", err)
	}
	logger.Log("SUCCESS: Upload session completed")

	return nil
}

func createUploadSession(config *Config, filename string, fileSize int64, logger *Logger) (string, error) {
	url := fmt.Sprintf("https://api.mod.io/v1/games/%d/mods/%d/files/multipart", config.GameID, config.ModID)

	payload := map[string]interface{}{
		"filename": filename,
		"filesize": fileSize,
	}

	jsonData, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}

	req, err := http.NewRequest("POST", url, bytes.NewBuffer(jsonData))
	if err != nil {
		return "", err
	}

	req.Header.Set("Authorization", "Bearer "+config.APIKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return "", fmt.Errorf("API error (status %d): %s", resp.StatusCode, string(body))
	}

	var result CreateSessionResponse
	if err := json.Unmarshal(body, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	return result.UploadID, nil
}

func uploadPart(config *Config, uploadID string, data []byte, partNumber int, logger *Logger) error {
	url := fmt.Sprintf("https://api.mod.io/v1/games/%d/mods/%d/files/multipart/%s", 
		config.GameID, config.ModID, uploadID)

	// Create multipart form
	body := &bytes.Buffer{}
	writer := multipart.NewWriter(body)

	part, err := writer.CreateFormFile("file", fmt.Sprintf("part_%d", partNumber))
	if err != nil {
		return err
	}

	if _, err := part.Write(data); err != nil {
		return err
	}

	if err := writer.WriteField("part_number", fmt.Sprintf("%d", partNumber)); err != nil {
		return err
	}

	writer.Close()

	req, err := http.NewRequest("POST", url, body)
	if err != nil {
		return err
	}

	req.Header.Set("Authorization", "Bearer "+config.APIKey)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("Accept", "application/json")

	client := &http.Client{Timeout: 300 * time.Second} // 5 minutes for large chunks
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	responseBody, _ := io.ReadAll(resp.Body)

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return fmt.Errorf("API error (status %d): %s", resp.StatusCode, string(responseBody))
	}

	return nil
}

func completeUpload(config *Config, uploadID string, logger *Logger) error {
	url := fmt.Sprintf("https://api.mod.io/v1/games/%d/mods/%d/files/multipart/%s/complete", 
		config.GameID, config.ModID, uploadID)

	req, err := http.NewRequest("POST", url, nil)
	if err != nil {
		return err
	}

	req.Header.Set("Authorization", "Bearer "+config.APIKey)
	req.Header.Set("Accept", "application/json")

	client := &http.Client{Timeout: 60 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return fmt.Errorf("API error (status %d): %s", resp.StatusCode, string(body))
	}

	return nil
}

