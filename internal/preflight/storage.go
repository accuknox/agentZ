/*
Copyright 2026 AccuKnox Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package preflight

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/skill"
)

const (
	artifactSize   = 8 << 20
	volumeDir      = "/data"
	exclusiveClaim = "ReadWriteOncePod"
)

// objectStorage proves create-only writes, which results and receipts rely
// on, and moves an artifact through presigned URLs as step pods do.
func (r *runner) objectStorage(ctx context.Context) (detail string, err error) {
	store := r.cfg.ObjectStore
	files, err := skill.Config{
		Endpoint:        store.Endpoint,
		Region:          store.Region,
		Bucket:          store.Bucket,
		AccessKeyID:     os.Getenv("AGENTZ_SKILLS_S3_ACCESS_KEY_ID"),
		SecretAccessKey: os.Getenv("AGENTZ_SKILLS_S3_SECRET_ACCESS_KEY"),
	}.S3(ctx)
	if err != nil {
		return "", err
	}
	prefix := "preflight/" + uuid.NewString() + "/"
	receipt, artifact := prefix+"receipt", prefix+"artifact"
	create := func(body string) error {
		_, err := files.PutObject(ctx, &s3.PutObjectInput{
			Bucket:      &store.Bucket,
			Key:         &receipt,
			Body:        strings.NewReader(body),
			IfNoneMatch: new("*"),
		})
		return err
	}
	if err := create("first"); err != nil {
		return "", fmt.Errorf("conditional write: %w", err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
		defer cancel()
		for _, key := range []string{receipt, artifact} {
			_, deleteErr := files.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &store.Bucket, Key: &key})
			err = errors.Join(err, deleteErr)
		}
	}()

	err = create("second")
	if err == nil {
		return "", errors.New("the store overwrote an object despite If-None-Match")
	}
	var apiErr smithy.APIError
	if !errors.As(err, &apiErr) || apiErr.ErrorCode() != "PreconditionFailed" {
		return "", fmt.Errorf("repeated conditional write: %w", err)
	}

	content := make([]byte, artifactSize)
	if _, err := rand.Read(content); err != nil {
		return "", err
	}
	signer := s3.NewPresignClient(files)
	upload, err := signer.PresignPutObject(ctx, &s3.PutObjectInput{Bucket: &store.Bucket, Key: &artifact})
	if err != nil {
		return "", err
	}
	if _, err := transfer(ctx, http.MethodPut, upload.URL, content); err != nil {
		return "", fmt.Errorf("upload artifact: %w", err)
	}
	download, err := signer.PresignGetObject(ctx, &s3.GetObjectInput{Bucket: &store.Bucket, Key: &artifact})
	if err != nil {
		return "", err
	}
	received, err := transfer(ctx, http.MethodGet, download.URL, nil)
	if err != nil {
		return "", fmt.Errorf("download artifact: %w", err)
	}
	if !bytes.Equal(received, content) {
		return "", errors.New("the downloaded artifact differs from the upload")
	}
	return "conditional writes and an artifact round trip succeeded", nil
}

func transfer(ctx context.Context, method, url string, body []byte) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New(resp.Status)
	}
	return io.ReadAll(resp.Body)
}

// observerVolume writes through one pod, proves a second cannot mount the
// claim meanwhile, then reads the data back after handing the volume over.
func (r *runner) observerVolume(ctx context.Context) (string, error) {
	size, err := resource.ParseQuantity(r.cfg.ObserverVolume.Size)
	if err != nil {
		return "", fmt.Errorf("parse observer volume size: %w", err)
	}
	claim := &corev1.PersistentVolumeClaim{
		ObjectMeta: r.probe("observer"),
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOncePod},
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceStorage: size},
			},
		},
	}
	if class := r.cfg.ObserverVolume.StorageClassName; class != "" {
		claim.Spec.StorageClassName = &class
	}
	if err := r.Create(ctx, claim); err != nil {
		return "", err
	}
	marker := uuid.NewString()
	mounted := func(name string, args ...string) *corev1.Pod {
		return r.pod(name, r.cfg.Placement, corev1.Container{
			Name:         "volume",
			Command:      []string{"/agentz", "preflight", "volume", "--dir=" + volumeDir, "--marker=" + marker},
			Args:         args,
			VolumeMounts: []corev1.VolumeMount{{Name: "data", MountPath: volumeDir}},
		}, corev1.Volume{
			Name: "data",
			VolumeSource: corev1.VolumeSource{
				PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: claim.Name},
			},
		})
	}

	writer := mounted("volume-writer", "--hold")
	write := writer.Spec.Containers[0].DeepCopy()
	write.Name, write.Args = "write", []string{"--write"}
	writer.Spec.InitContainers = []corev1.Container{*write}
	if err := r.Create(ctx, writer); err != nil {
		return "", err
	}
	err = r.await(ctx, writer, func() (string, error) {
		switch writer.Status.Phase {
		case corev1.PodRunning:
			return "", nil
		case corev1.PodFailed:
			return "", errors.New(podReason(writer))
		}
		return podReason(writer), nil
	})
	if err != nil {
		return "", err
	}

	reader := mounted("volume-reader")
	if err := r.Create(ctx, reader); err != nil {
		return "", err
	}
	err = r.await(ctx, reader, func() (string, error) {
		if reader.Status.Phase != corev1.PodPending {
			return "", errors.New("two pods mounted the claim at once")
		}
		reason := podReason(reader)
		if strings.Contains(reason, exclusiveClaim) {
			return "", nil
		}
		return reason, nil
	})
	if err != nil {
		return "", err
	}
	if err := r.Delete(ctx, writer); err != nil {
		return "", err
	}
	err = wait.PollUntilContextCancel(ctx, time.Second, true, func(ctx context.Context) (bool, error) {
		err := r.Get(ctx, client.ObjectKeyFromObject(writer), writer)
		return apierrors.IsNotFound(err), client.IgnoreNotFound(err)
	})
	if err != nil {
		return "", err
	}
	return "one pod at a time mounted the claim, and data survived the remount", r.await(ctx, reader, func() (string, error) {
		switch reader.Status.Phase {
		case corev1.PodSucceeded:
			return "", nil
		case corev1.PodFailed:
			return "", errors.New(podReason(reader))
		}
		return podReason(reader), nil
	})
}

// Volume runs in a probe pod. It writes marker to dir when asked, checks that
// dir holds it, and with hold keeps the volume mounted until ctx ends.
func Volume(ctx context.Context, dir, marker string, write, hold bool) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	if write {
		file, err := root.Create("marker")
		if err != nil {
			return err
		}
		_, err = file.WriteString(marker)
		if err := errors.Join(err, file.Sync(), file.Close()); err != nil {
			return err
		}
	}
	content, err := root.ReadFile("marker")
	if err != nil {
		return err
	}
	if string(content) != marker {
		return errors.New("the volume holds another volume's data")
	}
	if hold {
		<-ctx.Done()
	}
	return nil
}
